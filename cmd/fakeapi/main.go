package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"compras-remotas/internal/dispenser/batidos"
	"compras-remotas/internal/fakeapi"
	"compras-remotas/internal/logging"
)

func main() {
	var (
		batidosAddr     string
		snacksAddr      string
		adminAddr       string
		batidosKey      string
		batidosSecret   string
		batidosDeviceID string
		batidosGoodsID  string
		snacksAccessKey string
		snacksSecret    string
		mpAddr          string
		mpAccessToken   string
		mpWebhookSecret string
		mpWebhookURL    string
		telegramAddr    string
		batidosOutcome  string
		snacksOutcome   string
		callbackDelay   time.Duration
		snacksCallback  string
	)

	flag.StringVar(&batidosAddr, "batidos-addr", "127.0.0.1:9401", "dirección para la API falsa de batidos")
	flag.StringVar(&snacksAddr, "snacks-addr", "127.0.0.1:9402", "dirección para la API falsa de snacks")
	flag.StringVar(&adminAddr, "admin-addr", "127.0.0.1:9403", "dirección loopback para la administración del falso (sólo pruebas locales)")
	flag.StringVar(&batidosKey, "batidos-key", "mykey", "key que espera la API falsa de batidos")
	flag.StringVar(&batidosSecret, "batidos-secret", "mysecret", "secret usado para verificar el key-md5")
	flag.StringVar(&batidosDeviceID, "batidos-device", "dev-e2e-1", "device id de batidos para el que se siembra el catálogo")
	flag.StringVar(&batidosGoodsID, "batidos-goods", "goods-1", "goodsId listado y con stock que se siembra al arrancar; vacío desactiva la siembra")
	flag.StringVar(&snacksAccessKey, "snacks-access-key", "ak_test", "accessKey que espera la API falsa de snacks")
	flag.StringVar(&snacksSecret, "snacks-secret", "testsecret", "appSecret usado para verificar la firma HMAC")
	flag.StringVar(&mpAddr, "mp-addr", "127.0.0.1:9404", "dirección para el Mercado Pago falso")
	flag.StringVar(&mpAccessToken, "mp-access-token", "TEST-fake-token", "access token que espera el Mercado Pago falso")
	flag.StringVar(&mpWebhookSecret, "mp-webhook-secret", "fake-webhook-secret", "secreto con el que el Mercado Pago falso firma los webhooks")
	flag.StringVar(&mpWebhookURL, "mp-webhook-url", "", "URL completa del webhook, con el secreto de ruta (ej. http://127.0.0.1:8080/callbacks/mercadopago/<secreto>); vacía no envía avisos")
	flag.StringVar(&telegramAddr, "telegram-addr", "127.0.0.1:9405", "dirección para el Telegram falso (apuntá TELEGRAM_BASE_URL acá para no mandar avisos reales)")
	flag.StringVar(&batidosOutcome, "batidos-outcome", string(fakeapi.OutcomeDelivered), "qué hace la máquina de batidos tras el canje: manual, delivered, failed, stuck o lost")
	flag.StringVar(&snacksOutcome, "snacks-outcome", string(fakeapi.OutcomeDelivered), "qué hace la máquina de snacks tras el despacho: manual, delivered, failed, stuck o lost")
	flag.DurationVar(&callbackDelay, "callback-delay", 3*time.Second, "cuánto tarda la máquina simulada en terminar y avisar")
	flag.StringVar(&snacksCallback, "snacks-callback-url", "", "URL completa del callback de snacks, con el secreto (ej. http://127.0.0.1:8080/callbacks/snacks/<secreto>); vacía no envía avisos")
	flag.Parse()

	logger, err := logging.NewFromEnv(os.Stdout)
	if err != nil {
		logging.New(os.Stdout, slog.LevelInfo).Error("nivel de log inválido", "error", err)
		os.Exit(1)
	}

	if err := requireLoopback(adminAddr); err != nil {
		logger.Error("la administración del falso sólo puede escuchar en loopback", "addr", adminAddr, "error", err)
		os.Exit(1)
	}

	batidosBehavior, err := parseBehavior(batidosOutcome, callbackDelay)
	if err != nil {
		logger.Error("el resultado de batidos es inválido", "flag", "-batidos-outcome", "error", err)
		os.Exit(1)
	}
	snacksBehavior, err := parseBehavior(snacksOutcome, callbackDelay)
	if err != nil {
		logger.Error("el resultado de snacks es inválido", "flag", "-snacks-outcome", "error", err)
		os.Exit(1)
	}

	batidosFake := fakeapi.NewBatidos(batidosKey, batidosSecret)
	batidosFake.SetBehavior(batidosBehavior)
	snacksFake := fakeapi.NewSnacks(snacksAccessKey, snacksSecret)
	snacksFake.SetBehavior(snacksBehavior)
	snacksFake.SetCallbackURL(snacksCallback)

	logger.Info("máquinas simuladas",
		"batidos_outcome", batidosBehavior.Outcome,
		"snacks_outcome", snacksBehavior.Outcome,
		"callback_delay", callbackDelay.String(),
	)
	if snacksCallback == "" {
		logger.Warn("el falso de snacks no tiene URL de callback: los despachos no avisan a la API", "flag", "-snacks-callback-url")
	}

	if batidosGoodsID != "" {
		batidosFake.SetDeviceGoods(batidosDeviceID, []batidos.DeviceGoods{{ID: batidosGoodsID, Listing: true}})
		logger.Info("catálogo de batidos sembrado",
			"device_id", batidosDeviceID,
			"goods_id", batidosGoodsID,
		)
	} else {
		logger.Warn("la siembra del catálogo de batidos está desactivada: los productos hay que cargarlos por la administración",
			"path", "/admin/batidos/goods",
			"admin_url", "http://"+adminAddr,
		)
	}

	mpFake := fakeapi.NewMercadoPago(mpAccessToken, mpWebhookSecret, mpWebhookURL)
	if mpWebhookURL == "" {
		logger.Warn("el Mercado Pago falso no tiene URL de webhook: los pagos simulados no avisan a la API",
			"flag", "-mp-webhook-url",
		)
	}

	admin := fakeapi.NewAdmin(batidosFake, snacksFake, mpFake)

	errorLog := slog.NewLogLogger(logger.Handler(), slog.LevelError)
	servers := []*http.Server{
		{Addr: batidosAddr, Handler: batidosFake, ReadHeaderTimeout: 5 * time.Second, ErrorLog: errorLog},
		{Addr: snacksAddr, Handler: snacksFake, ReadHeaderTimeout: 5 * time.Second, ErrorLog: errorLog},
		{Addr: mpAddr, Handler: mpFake, ReadHeaderTimeout: 5 * time.Second, ErrorLog: errorLog},
		{Addr: adminAddr, Handler: admin, ReadHeaderTimeout: 5 * time.Second, ErrorLog: errorLog},
		{Addr: telegramAddr, Handler: fakeapi.NewTelegram(), ReadHeaderTimeout: 5 * time.Second, ErrorLog: errorLog},
	}

	logger.Warn("la administración del falso no tiene autenticación y sólo escucha en loopback: no la expongas fuera de esta máquina",
		"addr", adminAddr,
	)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var wg sync.WaitGroup
	for _, server := range servers {
		wg.Add(1)
		go func(server *http.Server) {
			defer wg.Done()
			logger.Info("API falsa escuchando", "base_url", "http://"+server.Addr)
			if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				logger.Error("la API falsa se detuvo de forma inesperada", "addr", server.Addr, "error", err)
				stop()
			}
		}(server)
	}

	<-ctx.Done()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, server := range servers {
		if err := server.Shutdown(shutdownCtx); err != nil {
			logger.Error("no se pudo cerrar de forma ordenada", "addr", server.Addr, "error", err)
		}
	}
	wg.Wait()
}

func parseBehavior(outcome string, delay time.Duration) (fakeapi.Behavior, error) {
	parsed, err := fakeapi.ParseOutcome(outcome)
	if err != nil {
		return fakeapi.Behavior{}, err
	}
	if delay < 0 {
		return fakeapi.Behavior{}, errors.New("-callback-delay no puede ser negativo")
	}
	return fakeapi.Behavior{Outcome: parsed, Delay: delay}, nil
}

func requireLoopback(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}

	if host == "" {
		return errors.New("falta la dirección: una dirección vacía escucha en todas las interfaces")
	}

	if host == "localhost" {
		return nil
	}

	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("%q no es una dirección IP ni localhost", host)
	}

	if !ip.IsLoopback() {
		return fmt.Errorf("%q no es loopback", host)
	}

	return nil
}
