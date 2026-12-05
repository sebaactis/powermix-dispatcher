package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"compras-remotas/internal/catalog"
	"compras-remotas/internal/config"
	"compras-remotas/internal/dispenser/batidos"
	"compras-remotas/internal/fakeapi"
	"compras-remotas/internal/logging"
	"compras-remotas/internal/migrate"
	"compras-remotas/migrations"
)

const (
	e2eKiosk         = "kiosk-e2e"
	e2eBatidosDevice = "dev-e2e-1"
	e2eBatidosGoods  = "goods-1"
	e2eSnacksMID     = "snacks-dev-1"
	e2eComboSimple   = "combo-batido-snack"
	e2eComboOtro     = "combo-batido-chocolate"
	e2eComboCents    = 420000

	e2eWait = 15 * time.Second
)

var e2eEnvOverrides = []string{
	"PUBLIC_BASE_URL", "STORE", "DATABASE_URL",
	"BATIDOS_KEY", "BATIDOS_SECRET", "SNACKS_ACCESS_KEY", "SNACKS_APP_SECRET",
	"BATIDOS_CALLBACK_SECRET", "SNACKS_CALLBACK_SECRET",
	"MP_BASE_URL", "MP_ACCESS_TOKEN", "MP_WEBHOOK_SECRET", "MP_CALLBACK_SECRET",
	"TELEGRAM_BASE_URL", "TELEGRAM_BOT_TOKEN", "TELEGRAM_CHAT_ID",
}

func TestMain(m *testing.M) {
	for _, name := range e2eEnvOverrides {
		_ = os.Unsetenv(name)
	}
	os.Exit(m.Run())
}

type e2eOptions struct {
	timings        timings
	batidos        fakeapi.Behavior
	snacks         fakeapi.Behavior
	snacksCallback bool
}

func defaultE2EOptions() e2eOptions {
	return e2eOptions{
		timings: timings{
			sweepInterval:     100 * time.Millisecond,
			lineDeadline:      time.Second,
			reconcileWindow:   time.Second,
			reconcileInterval: 200 * time.Millisecond,
			qrExpiry:          time.Minute,
			paymentAge:        300 * time.Millisecond,
			paymentGrace:      300 * time.Millisecond,
		},
		batidos:        fakeapi.Behavior{Outcome: fakeapi.OutcomeDelivered, Delay: 50 * time.Millisecond},
		snacks:         fakeapi.Behavior{Outcome: fakeapi.OutcomeDelivered, Delay: 50 * time.Millisecond},
		snacksCallback: true,
	}
}

type e2eRig struct {
	t        *testing.T
	apiURL   string
	batidos  *fakeapi.Batidos
	snacks   *fakeapi.Snacks
	mp       *fakeapi.MercadoPago
	telegram *fakeapi.Telegram
	keys     int
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newE2ERig(t *testing.T, opts e2eOptions) *e2eRig {
	t.Helper()

	var handler http.Handler = http.NotFoundHandler()
	api := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r)
	}))
	apiURL := "http://" + api.Listener.Addr().String()

	batidosFake := fakeapi.NewBatidos("e2e-key", "e2e-secret")
	batidosFake.SetDeviceGoods(e2eBatidosDevice, []batidos.DeviceGoods{{ID: e2eBatidosGoods, Listing: true}})
	batidosFake.SetBehavior(opts.batidos)

	snacksFake := fakeapi.NewSnacks("ak_e2e", "e2e-snacks-secret")
	snacksFake.SetBehavior(opts.snacks)
	if opts.snacksCallback {
		snacksFake.SetCallbackURL(apiURL + "/callbacks/snacks/e2e-snacks-cb")
	}

	mpFake := fakeapi.NewMercadoPago("TEST-e2e-token", "e2e-webhook-secret", apiURL+"/callbacks/mercadopago/e2e-mp-cb")
	telegramFake := fakeapi.NewTelegram()

	batidosSrv := httptest.NewServer(batidosFake)
	snacksSrv := httptest.NewServer(snacksFake)
	mpSrv := httptest.NewServer(mpFake)
	telegramSrv := httptest.NewServer(telegramFake)

	logs := &lockedBuffer{}
	logger := logging.New(logs, slog.LevelDebug)

	cfg := loadE2EConfig(t, apiURL, batidosSrv.URL, snacksSrv.URL, mpSrv.URL, telegramSrv.URL)
	combos, comboCatalog := loadE2ECatalog(t)

	if cfg.Store == config.StorePostgres {
		migrateE2EDatabase(t, cfg.DatabaseURL)
	}

	built, err := buildApp(cfg, combos, comboCatalog, logger, opts.timings)
	if err != nil {
		t.Fatalf("no se pudo construir el backend: %v", err)
	}
	handler = built.handler
	api.Start()

	ctx, cancel := context.WithCancel(context.Background())
	sweepDone := make(chan struct{})
	go func() {
		defer close(sweepDone)
		_ = built.runner.Run(ctx)
	}()

	t.Cleanup(func() {
		cancel()
		<-sweepDone
		batidosFake.WaitCallbacks()
		snacksFake.WaitCallbacks()
		built.engine.Wait()
		api.Close()
		batidosSrv.Close()
		snacksSrv.Close()
		mpSrv.Close()
		telegramSrv.Close()
		built.closeStore()

		if t.Failed() {
			t.Logf("logs del backend:\n%s", logs.String())
		}
	})

	return &e2eRig{
		t:        t,
		apiURL:   apiURL,
		batidos:  batidosFake,
		snacks:   snacksFake,
		mp:       mpFake,
		telegram: telegramFake,
	}
}

func loadE2EConfig(t *testing.T, apiURL, batidosURL, snacksURL, mpURL, telegramURL string) *config.Config {
	t.Helper()

	store, databaseURL := config.StoreMemory, ""
	if dsn := os.Getenv("TEST_DATABASE_URL"); dsn != "" {
		store, databaseURL = config.StorePostgres, dsn
	}

	file := map[string]any{
		"env":             config.EnvSandbox,
		"store":           store,
		"database_url":    databaseURL,
		"public_base_url": apiURL,
		"batidos": map[string]any{
			"base_url": batidosURL, "key": "e2e-key", "secret": "e2e-secret", "callback_secret": "e2e-batidos-cb",
		},
		"snacks": map[string]any{
			"base_url": snacksURL, "access_key": "ak_e2e", "app_secret": "e2e-snacks-secret", "callback_secret": "e2e-snacks-cb",
		},
		"mercadopago": map[string]any{
			"base_url": mpURL, "access_token": "TEST-e2e-token", "webhook_secret": "e2e-webhook-secret", "callback_secret": "e2e-mp-cb",
		},
		"telegram": map[string]any{
			"base_url": telegramURL, "bot_token": "e2e-bot", "chat_id": "-100e2e",
		},
		"kiosks": []map[string]any{{
			"id":        e2eKiosk,
			"name":      "Mueble E2E",
			"mp_pos_id": "POS-E2E",
			"machines": []map[string]any{
				{"type": "batidos", "name": "Batidos E2E", "device_id": e2eBatidosDevice, "device_no": "devno-e2e-1", "device_type_id": "dt-1"},
				{"type": "snacks", "name": "Snacks E2E", "mid": e2eSnacksMID},
			},
		}},
	}

	path := filepath.Join(t.TempDir(), "config.json")
	writeJSONFile(t, path, file)

	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("la configuración de la prueba no pasa la validación de producción: %v", err)
	}
	return cfg
}

func loadE2ECatalog(t *testing.T) ([]catalog.Combo, *catalog.Memory) {
	t.Helper()

	batido := map[string]any{"machine_type": "batidos", "sku": e2eBatidosGoods, "name": "Batido de vainilla", "price_cents": 280000}
	combos := []map[string]any{
		{
			"id": e2eComboSimple, "name": "Batido + Papas", "price_cents": e2eComboCents, "currency": "ARS", "active": true,
			"items": []map[string]any{
				batido,
				{"machine_type": "snacks", "sku": "prod_snack_1", "name": "Papas clásicas", "price_cents": 140000},
			},
		},
		{
			"id": e2eComboOtro, "name": "Batido + Maní", "price_cents": 380000, "currency": "ARS", "active": true,
			"items": []map[string]any{
				batido,
				{"machine_type": "snacks", "sku": "prod_snack_2", "name": "Maní salado", "price_cents": 100000},
			},
		},
	}

	path := filepath.Join(t.TempDir(), "combos.json")
	writeJSONFile(t, path, combos)

	loaded, err := catalog.LoadFile(path)
	if err != nil {
		t.Fatalf("el catálogo de la prueba no pasa la validación: %v", err)
	}
	memory, err := catalog.NewMemory(loaded)
	if err != nil {
		t.Fatalf("no se pudo armar el catálogo en memoria: %v", err)
	}
	return loaded, memory
}

func migrateE2EDatabase(t *testing.T, dsn string) {
	t.Helper()

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("no se pudo abrir TEST_DATABASE_URL: %v", err)
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := migrate.Apply(ctx, db, migrations.Files); err != nil {
		t.Fatalf("no se pudieron aplicar las migraciones: %v", err)
	}
}

func writeJSONFile(t *testing.T, path string, value any) {
	t.Helper()

	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("no se pudo serializar %s: %v", path, err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("no se pudo escribir %s: %v", path, err)
	}
}

type e2eLine struct {
	ID          string `json:"id"`
	MachineType string `json:"machine_type"`
	SKU         string `json:"sku"`
	State       string `json:"state"`
	Attempts    int    `json:"attempts"`
	LastError   string `json:"last_error"`
}

type e2eOrder struct {
	ID      string    `json:"id"`
	Status  string    `json:"status"`
	Lines   []e2eLine `json:"lines"`
	Payment *struct {
		Status string `json:"status"`
		QRData string `json:"qr_data"`
	} `json:"payment"`
}

func (o e2eOrder) line(machineType string) e2eLine {
	for _, line := range o.Lines {
		if line.MachineType == machineType {
			return line
		}
	}
	return e2eLine{}
}

func (r *e2eRig) clientKey() string {
	r.keys++
	return fmt.Sprintf("%s-%d", strings.ReplaceAll(r.t.Name(), "/", "-"), r.keys)
}

func (r *e2eRig) createOrder(comboID, clientKey string) (int, e2eOrder) {
	r.t.Helper()

	raw, _ := json.Marshal(map[string]string{"combo_id": comboID, "client_key": clientKey, "kiosk_id": e2eKiosk})
	resp, err := http.Post(r.apiURL+"/orders", "application/json", bytes.NewReader(raw))
	if err != nil {
		r.t.Fatalf("POST /orders: %v", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	var created e2eOrder
	if resp.StatusCode == http.StatusCreated {
		if err := json.Unmarshal(body, &created); err != nil {
			r.t.Fatalf("POST /orders devolvió un JSON ilegible: %v: %s", err, body)
		}
	}
	return resp.StatusCode, created
}

func (r *e2eRig) mustCreateOrder(comboID string) e2eOrder {
	r.t.Helper()

	status, created := r.createOrder(comboID, r.clientKey())
	if status != http.StatusCreated {
		r.t.Fatalf("POST /orders respondió %d, se esperaba 201", status)
	}
	if created.Status != "pending_payment" {
		r.t.Fatalf("la orden nueva quedó en %q, se esperaba pending_payment", created.Status)
	}
	if created.Payment == nil || created.Payment.Status != "pending" || created.Payment.QRData == "" {
		r.t.Fatalf("la orden nueva no trae un QR pendiente: %+v", created.Payment)
	}
	return created
}

func (r *e2eRig) order(id string) e2eOrder {
	r.t.Helper()

	resp, err := http.Get(r.apiURL + "/orders/" + id)
	if err != nil {
		r.t.Fatalf("GET /orders/%s: %v", id, err)
	}
	defer resp.Body.Close()

	var loaded e2eOrder
	if err := json.NewDecoder(resp.Body).Decode(&loaded); err != nil {
		r.t.Fatalf("GET /orders/%s devolvió un JSON ilegible: %v", id, err)
	}
	return loaded
}

func (r *e2eRig) waitFor(id string, describe string, done func(e2eOrder) bool) e2eOrder {
	r.t.Helper()

	deadline := time.Now().Add(e2eWait)
	var last e2eOrder
	for time.Now().Before(deadline) {
		last = r.order(id)
		if done(last) {
			return last
		}
		time.Sleep(50 * time.Millisecond)
	}
	r.t.Fatalf("la orden %s nunca llegó a %s; último estado: %s, líneas: %+v, pago: %+v", id, describe, last.Status, last.Lines, last.Payment)
	return last
}

func (r *e2eRig) waitStatus(id, status string) e2eOrder {
	r.t.Helper()
	return r.waitFor(id, status, func(o e2eOrder) bool { return o.Status == status })
}

func (r *e2eRig) pay(id string) {
	r.t.Helper()
	r.payAmount(id, 0)
}

func (r *e2eRig) payAmount(id string, cents int64) {
	r.t.Helper()

	if _, err := r.mp.Pay(id, cents); err != nil {
		r.t.Fatalf("no se pudo pagar en el Mercado Pago falso: %v", err)
	}
	r.notifyMP(id)
}

func (r *e2eRig) notifyMP(id string) {
	r.t.Helper()

	delivery, err := r.mp.Notify(id)
	if err != nil {
		r.t.Fatalf("no se pudo mandar el webhook de Mercado Pago: %v", err)
	}
	if !delivery.Sent || delivery.HTTPStatus != http.StatusOK {
		r.t.Fatalf("el webhook de Mercado Pago no fue aceptado: %+v", delivery)
	}
}

func (r *e2eRig) alerts() []string {
	messages := r.telegram.Messages()
	texts := make([]string, 0, len(messages))
	for _, message := range messages {
		texts = append(texts, message.Text)
	}
	return texts
}

func (r *e2eRig) waitAlert(title string) {
	r.t.Helper()

	deadline := time.Now().Add(e2eWait)
	for time.Now().Before(deadline) {
		for _, text := range r.alerts() {
			if strings.Contains(text, title) {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	r.t.Fatalf("nunca llegó a Telegram un aviso %q; avisos: %q", title, r.alerts())
}

func (r *e2eRig) expectNoAlerts() {
	r.t.Helper()

	time.Sleep(300 * time.Millisecond)
	if alerts := r.alerts(); len(alerts) > 0 {
		r.t.Fatalf("no se esperaban avisos a soporte y llegaron %d: %q", len(alerts), alerts)
	}
}

func expectLine(t *testing.T, o e2eOrder, machineType, state string, attempts int) {
	t.Helper()

	line := o.line(machineType)
	if line.State != state {
		t.Fatalf("la línea de %s quedó en %q, se esperaba %q (último error: %q)", machineType, line.State, state, line.LastError)
	}
	if attempts > 0 && line.Attempts != attempts {
		t.Fatalf("la línea de %s hizo %d intentos, se esperaban %d", machineType, line.Attempts, attempts)
	}
}

func expectCount(t *testing.T, what string, got, want int) {
	t.Helper()

	if got != want {
		t.Fatalf("%s = %d, se esperaba %d", what, got, want)
	}
}

func TestE2EComboEntregado(t *testing.T) {
	t.Parallel()
	rig := newE2ERig(t, defaultE2EOptions())

	created := rig.mustCreateOrder(e2eComboSimple)
	rig.pay(created.ID)

	final := rig.waitStatus(created.ID, "delivered")
	expectLine(t, final, "batidos", "delivered", 1)
	expectLine(t, final, "snacks", "delivered", 1)
	if final.Payment == nil || final.Payment.Status != "approved" {
		t.Fatalf("el pago quedó en %+v, se esperaba approved", final.Payment)
	}

	expectCount(t, "canjes en batidos", rig.batidos.RedeemedCodes(), 1)
	expectCount(t, "despachos en snacks", rig.snacks.ShipmentCount(created.ID), 1)
	rig.expectNoAlerts()
}

func TestE2EFallasDeMaquina(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		batidos   fakeapi.Outcome
		snacks    fakeapi.Outcome
		status    string
		batidosAt string
		snacksAt  string
		alert     string
	}{
		{"snacks no entrega", fakeapi.OutcomeDelivered, fakeapi.OutcomeFailed, "partial", "delivered", "failed", "Entrega parcial"},
		{"batidos no entrega", fakeapi.OutcomeFailed, fakeapi.OutcomeDelivered, "partial", "failed", "delivered", "Entrega parcial"},
		{"ninguna entrega", fakeapi.OutcomeFailed, fakeapi.OutcomeFailed, "failed", "failed", "failed", "Orden fallida"},
		{"callback de batidos perdido con entrega real", fakeapi.OutcomeLost, fakeapi.OutcomeDelivered, "delivered", "delivered", "delivered", ""},
		{"callback de snacks perdido", fakeapi.OutcomeDelivered, fakeapi.OutcomeLost, "in_doubt", "delivered", "in_doubt", "Orden en duda"},
		{"batidos trabado preparando", fakeapi.OutcomeStuck, fakeapi.OutcomeDelivered, "in_doubt", "in_doubt", "delivered", "Orden en duda"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			opts := defaultE2EOptions()
			opts.batidos.Outcome = tc.batidos
			opts.snacks.Outcome = tc.snacks
			rig := newE2ERig(t, opts)

			created := rig.mustCreateOrder(e2eComboSimple)
			rig.pay(created.ID)

			final := rig.waitStatus(created.ID, tc.status)
			expectLine(t, final, "batidos", tc.batidosAt, 1)
			expectLine(t, final, "snacks", tc.snacksAt, 1)

			if tc.alert == "" {
				rig.expectNoAlerts()
				return
			}
			rig.waitAlert(tc.alert)
			expectCount(t, "avisos a soporte", len(rig.alerts()), 1)
		})
	}
}

func TestE2ECallbackTardioResuelveLaDuda(t *testing.T) {
	t.Parallel()

	opts := defaultE2EOptions()
	opts.snacks.Outcome = fakeapi.OutcomeLost
	rig := newE2ERig(t, opts)

	created := rig.mustCreateOrder(e2eComboSimple)
	rig.pay(created.ID)
	rig.waitStatus(created.ID, "in_doubt")
	rig.waitAlert("Orden en duda")

	delivery, err := rig.snacks.SendCallback(created.ID, 1, "")
	if err != nil || delivery.HTTPStatus != http.StatusOK {
		t.Fatalf("el callback tardío de snacks no fue aceptado: %+v, %v", delivery, err)
	}

	final := rig.waitStatus(created.ID, "delivered")
	expectLine(t, final, "snacks", "delivered", 1)
}

func TestE2ECallbacksDuplicadosNoDuplicanNada(t *testing.T) {
	t.Parallel()

	opts := defaultE2EOptions()
	opts.batidos.Duplicate = true
	opts.snacks.Duplicate = true
	rig := newE2ERig(t, opts)

	created := rig.mustCreateOrder(e2eComboSimple)
	rig.pay(created.ID)

	final := rig.waitStatus(created.ID, "delivered")
	expectLine(t, final, "batidos", "delivered", 1)
	expectLine(t, final, "snacks", "delivered", 1)

	rig.batidos.WaitCallbacks()
	rig.snacks.WaitCallbacks()
	expectCount(t, "callbacks de batidos enviados", len(rig.batidos.Callbacks()), 2)
	expectCount(t, "callbacks de snacks enviados", len(rig.snacks.Callbacks()), 2)
	for _, delivery := range append(rig.batidos.Callbacks(), rig.snacks.Callbacks()...) {
		if delivery.HTTPStatus != http.StatusOK {
			t.Fatalf("un callback repetido no se acusó con 200: %+v", delivery)
		}
	}
	rig.expectNoAlerts()
}

func TestE2ERespuestaPerdidaNoDespachaDosVeces(t *testing.T) {
	t.Parallel()

	t.Run("snacks despacha pero la respuesta se pierde", func(t *testing.T) {
		t.Parallel()
		rig := newE2ERig(t, defaultE2EOptions())
		rig.snacks.FailNext(fakeapi.FaultLostResponse, 1)

		created := rig.mustCreateOrder(e2eComboSimple)
		rig.pay(created.ID)

		final := rig.waitStatus(created.ID, "delivered")
		expectLine(t, final, "snacks", "delivered", 1)
		expectCount(t, "despachos en snacks", rig.snacks.ShipmentCount(created.ID), 1)
	})

	t.Run("batidos prepara pero la respuesta se pierde", func(t *testing.T) {
		t.Parallel()
		rig := newE2ERig(t, defaultE2EOptions())
		rig.batidos.FailNext(fakeapi.BatidosOpProduce, fakeapi.FaultLostResponse, 1)

		created := rig.mustCreateOrder(e2eComboSimple)
		rig.pay(created.ID)

		final := rig.waitStatus(created.ID, "delivered")
		expectLine(t, final, "batidos", "delivered", 1)
		expectCount(t, "canjes en batidos", rig.batidos.RedeemedCodes(), 1)
	})

	t.Run("batidos se cae antes de preparar", func(t *testing.T) {
		t.Parallel()
		rig := newE2ERig(t, defaultE2EOptions())
		rig.batidos.FailNext(fakeapi.BatidosOpProduce, fakeapi.FaultError, 1)

		created := rig.mustCreateOrder(e2eComboSimple)
		rig.pay(created.ID)

		final := rig.waitStatus(created.ID, "partial")
		expectLine(t, final, "batidos", "failed", 1)
		expectLine(t, final, "snacks", "delivered", 1)
		expectCount(t, "canjes en batidos", rig.batidos.RedeemedCodes(), 0)
		rig.waitAlert("Entrega parcial")
	})
}

func TestE2ERechazoClaroSeReintenta(t *testing.T) {
	t.Parallel()

	t.Run("snacks rechaza el primer despacho", func(t *testing.T) {
		t.Parallel()
		rig := newE2ERig(t, defaultE2EOptions())
		rig.snacks.FailNext(fakeapi.FaultReject, 1)

		created := rig.mustCreateOrder(e2eComboSimple)
		rig.pay(created.ID)

		final := rig.waitStatus(created.ID, "delivered")
		expectLine(t, final, "snacks", "delivered", 2)
		expectCount(t, "despachos aceptados en snacks", rig.snacks.ShipmentCount(created.ID), 1)
		rig.expectNoAlerts()
	})

	t.Run("batidos rechaza la primera campaña", func(t *testing.T) {
		t.Parallel()
		rig := newE2ERig(t, defaultE2EOptions())
		rig.batidos.FailNext(fakeapi.BatidosOpCampaign, fakeapi.FaultReject, 1)

		created := rig.mustCreateOrder(e2eComboSimple)
		rig.pay(created.ID)

		final := rig.waitStatus(created.ID, "delivered")
		expectLine(t, final, "batidos", "delivered", 2)
		rig.expectNoAlerts()
	})

	t.Run("snacks rechaza los dos intentos", func(t *testing.T) {
		t.Parallel()
		rig := newE2ERig(t, defaultE2EOptions())
		rig.snacks.FailNext(fakeapi.FaultReject, 2)

		created := rig.mustCreateOrder(e2eComboSimple)
		rig.pay(created.ID)

		final := rig.waitStatus(created.ID, "partial")
		expectLine(t, final, "snacks", "failed", 2)
		expectCount(t, "despachos aceptados en snacks", rig.snacks.ShipmentCount(created.ID), 0)
		rig.waitAlert("Entrega parcial")
	})
}

func TestE2EChequeoPrevioNoCobraSiUnaMaquinaNoPuedeVender(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		romper func(*e2eRig)
	}{
		{"batidos fuera de línea", func(r *e2eRig) { r.batidos.SetDeviceOffline(e2eBatidosDevice) }},
		{"batidos averiada", func(r *e2eRig) { r.batidos.SetDeviceAbnormal(e2eBatidosDevice) }},
		{"batidos sin insumos", func(r *e2eRig) { r.batidos.SetDeviceOutOfStock(e2eBatidosDevice) }},
		{"batidos sin el producto", func(r *e2eRig) { r.batidos.SetDeviceGoods(e2eBatidosDevice, nil) }},
		{"snacks fuera de línea", func(r *e2eRig) { r.snacks.SetDeviceOnline(false) }},
		{"snacks sin stock del producto", func(r *e2eRig) { r.snacks.SetSlotStock("1", 0) }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newE2ERig(t, defaultE2EOptions())
			tc.romper(rig)

			status, _ := rig.createOrder(e2eComboSimple, rig.clientKey())
			if status != http.StatusConflict {
				t.Fatalf("POST /orders respondió %d, se esperaba 409 sin generar QR", status)
			}
			expectCount(t, "canjes en batidos", rig.batidos.RedeemedCodes(), 0)
		})
	}
}

func TestE2EPago(t *testing.T) {
	t.Parallel()

	t.Run("monto distinto no despacha", func(t *testing.T) {
		t.Parallel()
		rig := newE2ERig(t, defaultE2EOptions())

		created := rig.mustCreateOrder(e2eComboSimple)
		rig.payAmount(created.ID, e2eComboCents-100)

		final := rig.waitFor(created.ID, "pago amount_mismatch", func(o e2eOrder) bool {
			return o.Payment != nil && o.Payment.Status == "amount_mismatch"
		})
		if final.Status != "pending_payment" {
			t.Fatalf("la orden quedó en %q, se esperaba pending_payment", final.Status)
		}
		rig.waitAlert("Pago con monto distinto")
		expectCount(t, "canjes en batidos", rig.batidos.RedeemedCodes(), 0)
		expectCount(t, "despachos en snacks", rig.snacks.ShipmentCount(created.ID), 0)
	})

	t.Run("QR vencido avisado por webhook", func(t *testing.T) {
		t.Parallel()
		rig := newE2ERig(t, defaultE2EOptions())

		created := rig.mustCreateOrder(e2eComboSimple)
		if _, err := rig.mp.Expire(created.ID); err != nil {
			t.Fatalf("no se pudo expirar en el Mercado Pago falso: %v", err)
		}
		rig.notifyMP(created.ID)

		rig.waitStatus(created.ID, "cancelled")
		expectCount(t, "canjes en batidos", rig.batidos.RedeemedCodes(), 0)
	})

	t.Run("QR vencido sin webhook lo cancela el barrido", func(t *testing.T) {
		t.Parallel()
		opts := defaultE2EOptions()
		opts.timings.qrExpiry = time.Second
		rig := newE2ERig(t, opts)

		created := rig.mustCreateOrder(e2eComboSimple)

		rig.waitStatus(created.ID, "cancelled")
		expectCount(t, "canjes en batidos", rig.batidos.RedeemedCodes(), 0)
	})

	t.Run("webhook perdido lo recupera el barrido", func(t *testing.T) {
		t.Parallel()
		rig := newE2ERig(t, defaultE2EOptions())

		created := rig.mustCreateOrder(e2eComboSimple)
		if _, err := rig.mp.Pay(created.ID, 0); err != nil {
			t.Fatalf("no se pudo pagar en el Mercado Pago falso: %v", err)
		}

		rig.waitStatus(created.ID, "delivered")
		rig.expectNoAlerts()
	})

	t.Run("webhook repetido despacha una sola vez", func(t *testing.T) {
		t.Parallel()
		rig := newE2ERig(t, defaultE2EOptions())

		created := rig.mustCreateOrder(e2eComboSimple)
		rig.pay(created.ID)
		rig.notifyMP(created.ID)
		rig.notifyMP(created.ID)

		rig.waitStatus(created.ID, "delivered")
		expectCount(t, "canjes en batidos", rig.batidos.RedeemedCodes(), 1)
		expectCount(t, "despachos en snacks", rig.snacks.ShipmentCount(created.ID), 1)
	})

	t.Run("el mismo client_key devuelve la misma orden y el mismo QR", func(t *testing.T) {
		t.Parallel()
		rig := newE2ERig(t, defaultE2EOptions())

		key := rig.clientKey()
		firstStatus, first := rig.createOrder(e2eComboSimple, key)
		secondStatus, second := rig.createOrder(e2eComboSimple, key)

		if firstStatus != http.StatusCreated || secondStatus != http.StatusCreated {
			t.Fatalf("los dos POST /orders respondieron %d y %d, se esperaba 201 en ambos", firstStatus, secondStatus)
		}
		if first.ID != second.ID {
			t.Fatalf("el reintento creó otra orden: %s y %s", first.ID, second.ID)
		}
		if first.Payment == nil || second.Payment == nil || first.Payment.QRData != second.Payment.QRData {
			t.Fatalf("el reintento devolvió otro QR: %+v y %+v", first.Payment, second.Payment)
		}

		otherStatus, _ := rig.createOrder(e2eComboOtro, key)
		if otherStatus != http.StatusConflict {
			t.Fatalf("el mismo client_key con otro combo respondió %d, se esperaba 409", otherStatus)
		}
	})
}
