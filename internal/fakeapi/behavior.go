package fakeapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

type Outcome string

const (
	OutcomeManual    Outcome = "manual"
	OutcomeDelivered Outcome = "delivered"
	OutcomeFailed    Outcome = "failed"
	OutcomeStuck     Outcome = "stuck"
	OutcomeLost      Outcome = "lost"
)

func ParseOutcome(raw string) (Outcome, error) {
	switch outcome := Outcome(raw); outcome {
	case OutcomeManual, OutcomeDelivered, OutcomeFailed, OutcomeStuck, OutcomeLost:
		return outcome, nil
	default:
		return "", fmt.Errorf("resultado %q desconocido: usá manual, delivered, failed, stuck o lost", raw)
	}
}

type Behavior struct {
	Outcome   Outcome
	Delay     time.Duration
	Duplicate bool
}

type FaultMode string

const (
	FaultReject       FaultMode = "reject"
	FaultError        FaultMode = "error"
	FaultLostResponse FaultMode = "lost_response"
)

func ParseFaultMode(raw string) (FaultMode, error) {
	switch mode := FaultMode(raw); mode {
	case FaultReject, FaultError, FaultLostResponse:
		return mode, nil
	default:
		return "", fmt.Errorf("modo de falla %q desconocido: usá reject, error o lost_response", raw)
	}
}

type faults struct {
	mu      sync.Mutex
	pending map[string][]FaultMode
}

func (f *faults) push(op string, mode FaultMode, count int) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.pending == nil {
		f.pending = make(map[string][]FaultMode)
	}
	for i := 0; i < count; i++ {
		f.pending[op] = append(f.pending[op], mode)
	}
}

func (f *faults) take(op string) (FaultMode, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	queue := f.pending[op]
	if len(queue) == 0 {
		return "", false
	}
	f.pending[op] = queue[1:]
	return queue[0], true
}

const callbackTimeout = 5 * time.Second

type CallbackDelivery struct {
	URL        string
	HTTPStatus int
	Error      string
}

type callbackSender struct {
	client *http.Client

	mu         sync.Mutex
	deliveries []CallbackDelivery
	inFlight   sync.WaitGroup
}

func newCallbackSender() *callbackSender {
	return &callbackSender{client: &http.Client{Timeout: callbackTimeout}}
}

func (s *callbackSender) later(delay time.Duration, task func()) {
	s.inFlight.Add(1)
	go func() {
		defer s.inFlight.Done()
		if delay > 0 {
			time.Sleep(delay)
		}
		task()
	}()
}

func (s *callbackSender) post(target string, body any) CallbackDelivery {
	delivery := CallbackDelivery{URL: target}

	raw, err := json.Marshal(body)
	if err != nil {
		delivery.Error = err.Error()
		return s.record(delivery)
	}

	resp, err := s.client.Post(target, "application/json", bytes.NewReader(raw))
	if err != nil {
		delivery.Error = err.Error()
		return s.record(delivery)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))

	delivery.HTTPStatus = resp.StatusCode
	return s.record(delivery)
}

func (s *callbackSender) record(delivery CallbackDelivery) CallbackDelivery {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.deliveries = append(s.deliveries, delivery)
	return delivery
}

func (s *callbackSender) Deliveries() []CallbackDelivery {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]CallbackDelivery(nil), s.deliveries...)
}

func (s *callbackSender) Wait() {
	s.inFlight.Wait()
}
