package fakeapi

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
)

const telegramMaxBodyBytes = 64 << 10

type TelegramMessage struct {
	Token  string
	ChatID string
	Text   string
}

type Telegram struct {
	mu       sync.Mutex
	messages []TelegramMessage
}

func NewTelegram() *Telegram {
	return &Telegram{}
}

func (t *Telegram) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token, ok := telegramToken(r.URL.Path)
	if !ok || r.Method != http.MethodPost {
		respondTelegram(w, http.StatusNotFound, false, "Not Found")
		return
	}

	raw, err := io.ReadAll(io.LimitReader(r.Body, telegramMaxBodyBytes))
	if err != nil {
		respondTelegram(w, http.StatusBadRequest, false, "Bad Request: cuerpo ilegible")
		return
	}

	var body struct {
		ChatID string `json:"chat_id"`
		Text   string `json:"text"`
	}
	if err := json.Unmarshal(raw, &body); err != nil || body.ChatID == "" || body.Text == "" {
		respondTelegram(w, http.StatusBadRequest, false, "Bad Request: faltan chat_id o text")
		return
	}

	t.mu.Lock()
	t.messages = append(t.messages, TelegramMessage{Token: token, ChatID: body.ChatID, Text: body.Text})
	t.mu.Unlock()

	respondTelegram(w, http.StatusOK, true, "")
}

func (t *Telegram) Messages() []TelegramMessage {
	t.mu.Lock()
	defer t.mu.Unlock()

	return append([]TelegramMessage(nil), t.messages...)
}

func telegramToken(path string) (string, bool) {
	rest, found := strings.CutPrefix(path, "/bot")
	if !found {
		return "", false
	}
	token, method, found := strings.Cut(rest, "/")
	if !found || token == "" || method != "sendMessage" {
		return "", false
	}
	return token, true
}

func respondTelegram(w http.ResponseWriter, status int, ok bool, description string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)

	payload := map[string]any{"ok": ok}
	if ok {
		payload["result"] = map[string]any{}
	} else {
		payload["error_code"] = status
		payload["description"] = description
	}
	_ = json.NewEncoder(w).Encode(payload)
}
