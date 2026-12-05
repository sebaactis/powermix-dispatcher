package fakeapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func postAdmin(t *testing.T, handler http.Handler, path, body string) (int, map[string]any) {
	t.Helper()

	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	var payload map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &payload)
	return rec.Code, payload
}

func TestAdminBehaviorValidatesOutcomeAndDelay(t *testing.T) {
	admin := NewAdmin(NewBatidos("k", "s"), NewSnacks("ak", "as"), nil)

	cases := []struct {
		path string
		body string
		want int
	}{
		{"/admin/batidos/behavior", `{"outcome":"delivered","delay_ms":10}`, http.StatusOK},
		{"/admin/snacks/behavior", `{"outcome":"lost","duplicate":true}`, http.StatusOK},
		{"/admin/batidos/behavior", `{"outcome":"explota"}`, http.StatusBadRequest},
		{"/admin/snacks/behavior", `{"outcome":"failed","delay_ms":-1}`, http.StatusBadRequest},
	}

	for _, tc := range cases {
		if got, payload := postAdmin(t, admin, tc.path, tc.body); got != tc.want {
			t.Fatalf("%s %s respondió %d (%v), se esperaba %d", tc.path, tc.body, got, payload, tc.want)
		}
	}
}

func TestAdminFailValidatesOperationAndMode(t *testing.T) {
	admin := NewAdmin(NewBatidos("k", "s"), NewSnacks("ak", "as"), nil)

	cases := []struct {
		path string
		body string
		want int
	}{
		{"/admin/batidos/fail", `{"op":"produce","mode":"lost_response"}`, http.StatusOK},
		{"/admin/batidos/fail", `{"op":"campaign","mode":"reject","count":2}`, http.StatusOK},
		{"/admin/batidos/fail", `{"op":"otra","mode":"reject"}`, http.StatusBadRequest},
		{"/admin/snacks/fail", `{"mode":"error"}`, http.StatusOK},
		{"/admin/snacks/fail", `{"mode":"timeout"}`, http.StatusBadRequest},
		{"/admin/snacks/fail", `{"mode":"reject","count":-1}`, http.StatusBadRequest},
	}

	for _, tc := range cases {
		if got, payload := postAdmin(t, admin, tc.path, tc.body); got != tc.want {
			t.Fatalf("%s %s respondió %d (%v), se esperaba %d", tc.path, tc.body, got, payload, tc.want)
		}
	}
}

func TestAdminCallbacksFailClearlyWithoutDataOrURL(t *testing.T) {
	admin := NewAdmin(NewBatidos("k", "s"), NewSnacks("ak", "as"), nil)

	if got, _ := postAdmin(t, admin, "/admin/batidos/callback", `{"code":"999999"}`); got != http.StatusConflict {
		t.Fatalf("callback de un código inexistente respondió %d, se esperaba 409", got)
	}
	if got, _ := postAdmin(t, admin, "/admin/snacks/callback", `{"payment_order_id":"o-1","status":1}`); got != http.StatusConflict {
		t.Fatalf("callback de snacks sin despachos respondió %d, se esperaba 409", got)
	}
	if got, _ := postAdmin(t, admin, "/admin/snacks/callback", `{"payment_order_id":"o-1"}`); got != http.StatusBadRequest {
		t.Fatalf("callback de snacks sin status respondió %d, se esperaba 400", got)
	}
}

func TestSnacksFaultRejectAnswersBusinessErrorAndDoesNotRecord(t *testing.T) {
	fake := NewSnacks("ak", "as")
	fake.FailNext(FaultReject, 1)

	rec := httptest.NewRecorder()
	respondSnacksFault(rec, FaultReject)
	if rec.Code != http.StatusBadRequest || !bytes.Contains(rec.Body.Bytes(), []byte(`"code":40010`)) {
		t.Fatalf("el rechazo simulado respondió %d %s, se esperaba 400 con code 40010", rec.Code, rec.Body.String())
	}

	if mode, ok := fake.faults.take(SnacksOpShipment); !ok || mode != FaultReject {
		t.Fatalf("la falla encolada es %q (%v), se esperaba reject", mode, ok)
	}
	if _, ok := fake.faults.take(SnacksOpShipment); ok {
		t.Fatal("la falla se consumió dos veces: count=1 debe afectar un solo pedido")
	}
}

func TestTelegramFakeRecordsMessages(t *testing.T) {
	fake := NewTelegram()
	srv := httptest.NewServer(fake)
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/botTOKEN/sendMessage", "application/json", strings.NewReader(`{"chat_id":"-1","text":"hola"}`))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sendMessage respondió %d, se esperaba 200", resp.StatusCode)
	}

	resp, err = http.Post(srv.URL+"/botTOKEN/getUpdates", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("un método distinto de sendMessage respondió %d, se esperaba 404", resp.StatusCode)
	}

	messages := fake.Messages()
	if len(messages) != 1 || messages[0].Token != "TOKEN" || messages[0].ChatID != "-1" || messages[0].Text != "hola" {
		t.Fatalf("mensajes registrados: %+v", messages)
	}
}
