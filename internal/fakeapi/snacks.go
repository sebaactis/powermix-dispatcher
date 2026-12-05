package fakeapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"time"

	"compras-remotas/internal/dispenser/snacks"
)

const snacksShipmentPath = "/open/v7/device/remote/shipment"

const snacksDevicesPath = "/open/v7/device/page"

const snacksSlotsPath = "/open/v7/device/slotlist"

const snacksOrdersPath = "/open/v7/order/page"

const defaultSnacksDeviceCode = "snacks-dev-1"

const SnacksOpShipment = "shipment"

const (
	snacksShipmentFailed    = 0
	snacksShipmentSucceeded = 1

	snacksFailureReason = "falla simulada: el producto no cayó"
)

type shipment struct {
	paymentOrderID string
	mid            string
	productIDs     []string
	lineIDs        []string
	retailPrices   []float64
	count          int
	seq            int
	orderNo        string
	createdAt      time.Time
	results        []shipmentResult
}

type shipmentResult struct {
	productID string
	status    int
	reason    string
}

type deviceState struct {
	deviceCode          string
	deviceName          string
	deviceTypeName      string
	onlineStatus        int
	sellStatus          int
	faultState          int
	lockType            int
	stockoutState       int
	shortageAlarmNumber int
}

type slotState struct {
	slotID      string
	slotNo      string
	slotStatus  int
	stock       int
	capacity    int
	productID   string
	productName string
	price       float64
}

type Snacks struct {
	accessKey string
	appSecret string

	mu        sync.Mutex
	nonces    map[string]time.Time
	shipments map[string]*shipment
	device    deviceState
	slots     []slotState

	orderSeq        int
	orderStatus     int
	orderStatusName string
	ordersEmpty     bool

	callbackURL string
	behavior    Behavior
	faults      faults
	callbacks   *callbackSender
}

func NewSnacks(accessKey, appSecret string) *Snacks {
	return &Snacks{
		accessKey: accessKey,
		appSecret: appSecret,
		behavior:  Behavior{Outcome: OutcomeManual},
		callbacks: newCallbackSender(),
		nonces:    make(map[string]time.Time),
		shipments: make(map[string]*shipment),
		device: deviceState{
			deviceCode:     defaultSnacksDeviceCode,
			deviceName:     "Snack Powermix",
			deviceTypeName: "Powermix Snacks",
			onlineStatus:   1,
			sellStatus:     1,
		},
		slots: []slotState{
			{
				slotID:      "slot-1",
				slotNo:      "1",
				slotStatus:  1,
				stock:       5,
				capacity:    10,
				productID:   "prod_snack_1",
				productName: "Papas clásicas",
				price:       0.01,
			},
			{
				slotID:      "slot-2",
				slotNo:      "2",
				slotStatus:  1,
				stock:       3,
				capacity:    10,
				productID:   "prod_snack_2",
				productName: "Maní salado",
				price:       0.01,
			},
		},
	}
}

func (o *Snacks) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case snacksShipmentPath:
		o.handleShipment(w, r)
	case snacksDevicesPath:
		o.handleDevices(w, r)
	case snacksSlotsPath:
		o.handleSlots(w, r)
	case snacksOrdersPath:
		o.handleOrders(w, r)
	default:
		respondSnacks(w, http.StatusNotFound, 400, "ruta desconocida", nil)
	}
}

func (o *Snacks) authorize(w http.ResponseWriter, r *http.Request) bool {
	now := time.Now()
	switch err := snacks.VerifySignature(o.appSecret, r.Method, r.URL.Path, r.Header, now); {
	case errors.Is(err, snacks.ErrMissingHeader):
		respondSnacks(w, http.StatusBadRequest, 40001, "falta un header obligatorio", nil)
		return false
	case errors.Is(err, snacks.ErrSkewedTimestamp):
		respondSnacks(w, http.StatusBadRequest, 40003, "timestamp fuera de la ventana", nil)
		return false
	case errors.Is(err, snacks.ErrBadSignature):
		respondSnacks(w, http.StatusUnauthorized, 40004, "la firma no coincide", nil)
		return false
	case err != nil:
		respondSnacks(w, http.StatusBadRequest, 40001, err.Error(), nil)
		return false
	}

	nonce := r.Header.Get("nonce")
	o.mu.Lock()
	_, replayed := o.nonces[nonce]
	if !replayed {
		o.pruneNoncesLocked(now)
		o.nonces[nonce] = now
	}
	o.mu.Unlock()

	if replayed {
		respondSnacks(w, http.StatusBadRequest, 40005, "nonce repetido", nil)
		return false
	}
	return true
}

func (o *Snacks) handleShipment(w http.ResponseWriter, r *http.Request) {
	if !o.authorize(w, r) {
		return
	}

	var req struct {
		PaymentOrderID string `json:"PaymentOrderId"`
		MID            string `json:"Mid"`
		Products       []struct {
			OrderProductID string `json:"OrderProductId"`
			ProductID      string `json:"ProductId"`
			ItemPricing    struct {
				RetailPrice float64 `json:"retailPrice"`
			} `json:"ItemPricing"`
		} `json:"DeviceRemoteShipmentProducts"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondSnacks(w, http.StatusBadRequest, 400, "cuerpo inválido", nil)
		return
	}
	if req.PaymentOrderID == "" || req.MID == "" {
		respondSnacks(w, http.StatusBadRequest, 400, "PaymentOrderId y Mid son obligatorios", nil)
		return
	}
	if len(req.Products) == 0 {
		respondSnacks(w, http.StatusBadRequest, 400, "DeviceRemoteShipmentProducts está vacío", nil)
		return
	}
	for _, p := range req.Products {
		if p.ProductID == "" {
			respondSnacks(w, http.StatusBadRequest, 400, "cada producto necesita un ProductId", nil)
			return
		}
	}

	fault, faulted := o.faults.take(SnacksOpShipment)
	if faulted && fault != FaultLostResponse {
		respondSnacksFault(w, fault)
		return
	}

	o.mu.Lock()
	record, ok := o.shipments[req.PaymentOrderID]
	if !ok {
		o.orderSeq++
		record = &shipment{
			paymentOrderID: req.PaymentOrderID,
			mid:            req.MID,
			seq:            o.orderSeq,
			orderNo:        "SN" + strconv.Itoa(o.orderSeq),
			createdAt:      time.Now(),
		}
		o.shipments[req.PaymentOrderID] = record
	}
	record.count++
	lineIDs := make([]string, 0, len(req.Products))
	for _, p := range req.Products {
		record.productIDs = append(record.productIDs, p.ProductID)
		record.lineIDs = append(record.lineIDs, p.OrderProductID)
		record.retailPrices = append(record.retailPrices, p.ItemPricing.RetailPrice)
		lineIDs = append(lineIDs, p.OrderProductID)
	}
	o.scheduleOutcomeLocked(req.PaymentOrderID, lineIDs)
	o.mu.Unlock()

	if faulted {
		respondSnacksFault(w, fault)
		return
	}

	respondSnacks(w, http.StatusOK, 200, "ok", map[string]any{})
}

func (o *Snacks) handleDevices(w http.ResponseWriter, r *http.Request) {
	if !o.authorize(w, r) {
		return
	}

	query := r.URL.Query()
	page, err := strconv.Atoi(query.Get("Page"))
	if err != nil || page < 1 {
		respondSnacks(w, http.StatusBadRequest, 400, "Page es obligatorio y debe ser un entero positivo", nil)
		return
	}
	pageSize, err := strconv.Atoi(query.Get("PageSize"))
	if err != nil || pageSize < 1 {
		respondSnacks(w, http.StatusBadRequest, 400, "PageSize es obligatorio y debe ser un entero positivo", nil)
		return
	}

	o.mu.Lock()
	device := o.device
	o.mu.Unlock()

	items := make([]map[string]any, 0, 1)
	if code := query.Get("DeviceCode"); code == "" || code == device.deviceCode {
		items = append(items, map[string]any{
			"deviceCode":          device.deviceCode,
			"deviceName":          device.deviceName,
			"deviceTypeName":      device.deviceTypeName,
			"onlineStatus":        device.onlineStatus,
			"sellStatus":          device.sellStatus,
			"faultState":          device.faultState,
			"lockType":            device.lockType,
			"stockoutState":       device.stockoutState,
			"shortageAlarmNumber": device.shortageAlarmNumber,
		})
	}

	total := len(items)
	totalPages := 0
	if total > 0 {
		totalPages = (total + pageSize - 1) / pageSize
	}
	if page > totalPages {
		items = make([]map[string]any, 0)
	}

	respondSnacks(w, http.StatusOK, 200, "ok", map[string]any{
		"page":        page,
		"pageSize":    pageSize,
		"total":       total,
		"totalPages":  totalPages,
		"items":       items,
		"hasPrevPage": page > 1,
		"hasNextPage": page < totalPages,
	})
}

func (o *Snacks) handleSlots(w http.ResponseWriter, r *http.Request) {
	if !o.authorize(w, r) {
		return
	}

	o.mu.Lock()
	deviceCode := o.device.deviceCode
	slots := make([]slotState, len(o.slots))
	copy(slots, o.slots)
	o.mu.Unlock()

	items := make([]map[string]any, 0, len(slots))
	if code := r.URL.Query().Get("DeviceCode"); code == "" || code == deviceCode {
		for _, slot := range slots {
			items = append(items, map[string]any{
				"slotId":      slot.slotID,
				"slotNo":      slot.slotNo,
				"slotStatus":  slot.slotStatus,
				"stock":       slot.stock,
				"capacity":    slot.capacity,
				"productId":   slot.productID,
				"productName": slot.productName,
				"price":       slot.price,
			})
		}
	}

	respondSnacks(w, http.StatusOK, 200, "ok", items)
}

func (o *Snacks) handleOrders(w http.ResponseWriter, r *http.Request) {
	if !o.authorize(w, r) {
		return
	}

	query := r.URL.Query()
	page, err := strconv.Atoi(query.Get("Page"))
	if err != nil || page < 1 {
		respondSnacks(w, http.StatusBadRequest, 400, "Page es obligatorio y debe ser un entero positivo", nil)
		return
	}
	pageSize, err := strconv.Atoi(query.Get("PageSize"))
	if err != nil || pageSize < 1 {
		respondSnacks(w, http.StatusBadRequest, 400, "PageSize es obligatorio y debe ser un entero positivo", nil)
		return
	}

	deviceCode := query.Get("DeviceCode")
	orderNo := query.Get("OrderNo")

	o.mu.Lock()
	status := o.orderStatus
	statusName := o.orderStatusName
	empty := o.ordersEmpty
	records := make([]shipment, 0, len(o.shipments))
	for _, record := range o.shipments {
		records = append(records, *record)
	}
	o.mu.Unlock()

	items := make([]map[string]any, 0, len(records))
	if !empty {
		sort.Slice(records, func(i, j int) bool { return records[i].seq < records[j].seq })
		for _, record := range records {
			if deviceCode != "" && deviceCode != record.mid {
				continue
			}
			if orderNo != "" && orderNo != record.orderNo {
				continue
			}

			amount := sumSnacksPrices(record.retailPrices)
			createdAt := record.createdAt.Format(time.RFC3339)
			items = append(items, map[string]any{
				"orderNo":            record.orderNo,
				"transactionOrderNo": record.paymentOrderID,
				"deviceCode":         record.mid,
				"orderStatus":        status,
				"orderStatusName":    statusName,
				"orderAmount":        amount,
				"payAmount":          amount,
				"payTime":            createdAt,
				"orderCreatedTime":   createdAt,
			})
		}
	}

	total := len(items)
	totalPages := 0
	if total > 0 {
		totalPages = (total + pageSize - 1) / pageSize
	}
	if page > totalPages {
		items = make([]map[string]any, 0)
	}

	respondSnacks(w, http.StatusOK, 200, "ok", map[string]any{
		"page":        page,
		"pageSize":    pageSize,
		"total":       total,
		"totalPages":  totalPages,
		"items":       items,
		"hasPrevPage": page > 1,
		"hasNextPage": page < totalPages,
	})
}

func sumSnacksPrices(prices []float64) float64 {
	total := 0.0
	for _, price := range prices {
		total += price
	}
	return total
}

func (o *Snacks) pruneNoncesLocked(now time.Time) {
	if len(o.nonces) < 1000 {
		return
	}
	for nonce, at := range o.nonces {
		if now.Sub(at) > 10*time.Minute {
			delete(o.nonces, nonce)
		}
	}
}

func (o *Snacks) ShipmentCount(paymentOrderID string) int {
	o.mu.Lock()
	defer o.mu.Unlock()

	if record, ok := o.shipments[paymentOrderID]; ok {
		return record.count
	}
	return 0
}

func (o *Snacks) SetResult(paymentOrderID string, status int, reason string) {
	o.mu.Lock()
	defer o.mu.Unlock()

	record, ok := o.shipments[paymentOrderID]
	if !ok {
		return
	}
	record.results = nil
	for _, productID := range record.productIDs {
		record.results = append(record.results, shipmentResult{productID: productID, status: status, reason: reason})
	}
}

func (o *Snacks) ShipmentProducts(paymentOrderID string) []string {
	o.mu.Lock()
	defer o.mu.Unlock()

	record, ok := o.shipments[paymentOrderID]
	if !ok {
		return nil
	}
	products := make([]string, len(record.productIDs))
	copy(products, record.productIDs)
	return products
}

func (o *Snacks) ShipmentRetailPrices(paymentOrderID string) []float64 {
	o.mu.Lock()
	defer o.mu.Unlock()

	record, ok := o.shipments[paymentOrderID]
	if !ok {
		return nil
	}
	prices := make([]float64, len(record.retailPrices))
	copy(prices, record.retailPrices)
	return prices
}

func (o *Snacks) SetOrderStatus(status int, name string) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.orderStatus = status
	o.orderStatusName = name
}

func (o *Snacks) SetOrdersEmpty(empty bool) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.ordersEmpty = empty
}

func (o *Snacks) SetDeviceOnline(online bool) {
	o.mu.Lock()
	defer o.mu.Unlock()

	if online {
		o.device.onlineStatus = 1
		return
	}
	o.device.onlineStatus = 0
}

func (o *Snacks) SetSellStatus(status snacks.SellStatus) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.device.sellStatus = int(status)
}

func (o *Snacks) SetFaultState(state snacks.FaultState) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.device.faultState = int(state)
}

func (o *Snacks) SetLockType(lockType snacks.LockType) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.device.lockType = int(lockType)
}

func (o *Snacks) SetStockoutState(state snacks.StockoutState) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.device.stockoutState = int(state)
}

func (o *Snacks) SetSlotStock(slotNo string, stock int) {
	o.mu.Lock()
	defer o.mu.Unlock()

	for i := range o.slots {
		if o.slots[i].slotNo == slotNo {
			o.slots[i].stock = stock
		}
	}
}

func (o *Snacks) SetSlotStatus(slotNo string, status snacks.SlotStatus) {
	o.mu.Lock()
	defer o.mu.Unlock()

	for i := range o.slots {
		if o.slots[i].slotNo == slotNo {
			o.slots[i].slotStatus = int(status)
		}
	}
}

func respondSnacks(w http.ResponseWriter, httpStatus, code int, message string, result any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(httpStatus)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"success": code == 200,
		"code":    code,
		"message": message,
		"result":  result,
	})
}

func (o *Snacks) SetCallbackURL(target string) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.callbackURL = target
}

func (o *Snacks) SetBehavior(behavior Behavior) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.behavior = behavior
}

func (o *Snacks) FailNext(mode FaultMode, count int) {
	o.faults.push(SnacksOpShipment, mode, count)
}

func (o *Snacks) Callbacks() []CallbackDelivery {
	return o.callbacks.Deliveries()
}

func (o *Snacks) WaitCallbacks() {
	o.callbacks.Wait()
}

func (o *Snacks) SendCallback(paymentOrderID string, status int, reason string) (CallbackDelivery, error) {
	o.mu.Lock()
	record, ok := o.shipments[paymentOrderID]
	if !ok {
		o.mu.Unlock()
		return CallbackDelivery{}, fmt.Errorf("el falso de snacks no recibió despachos para %q", paymentOrderID)
	}
	target := o.callbackURL
	body := snacksCallbackBody(record, record.lineIDs, status, reason)
	o.mu.Unlock()

	if target == "" {
		return CallbackDelivery{}, errors.New("el falso de snacks no tiene URL de callback configurada")
	}
	return o.callbacks.post(target, body), nil
}

func snacksCallbackBody(record *shipment, lineIDs []string, status int, reason string) map[string]any {
	results := make([]map[string]any, 0, len(lineIDs))
	for _, lineID := range lineIDs {
		result := map[string]any{
			"SubOrderNo":     record.orderNo + "-" + lineID,
			"ThirdOrderNo":   lineID,
			"ShipmentStatus": status,
		}
		if reason != "" {
			result["ShipmentErrorReason"] = reason
		}
		results = append(results, result)
	}

	return map[string]any{
		"OrderNo":             record.orderNo,
		"PaymentOrderId":      record.paymentOrderID,
		"Mid":                 record.mid,
		"OrderProductResults": results,
	}
}

func (o *Snacks) scheduleOutcomeLocked(paymentOrderID string, lineIDs []string) {
	behavior := o.behavior
	if behavior.Outcome == OutcomeManual || behavior.Outcome == "" {
		return
	}

	o.callbacks.later(behavior.Delay, func() {
		status, reason := snacksShipmentSucceeded, ""
		if behavior.Outcome == OutcomeFailed {
			status, reason = snacksShipmentFailed, snacksFailureReason
		}

		o.mu.Lock()
		record, ok := o.shipments[paymentOrderID]
		if ok && behavior.Outcome != OutcomeStuck {
			for _, productID := range record.productIDs {
				record.results = append(record.results, shipmentResult{productID: productID, status: status, reason: reason})
			}
		}
		target := o.callbackURL
		var body map[string]any
		if ok {
			body = snacksCallbackBody(record, lineIDs, status, reason)
		}
		o.mu.Unlock()

		if !ok || target == "" || behavior.Outcome == OutcomeStuck || behavior.Outcome == OutcomeLost {
			return
		}

		sends := 1
		if behavior.Duplicate {
			sends = 2
		}
		for i := 0; i < sends; i++ {
			o.callbacks.post(target, body)
		}
	})
}

func respondSnacksFault(w http.ResponseWriter, mode FaultMode) {
	if mode == FaultReject {
		respondSnacks(w, http.StatusBadRequest, 40010, "rechazo simulado por el falso", nil)
		return
	}
	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(http.StatusInternalServerError)
	_, _ = w.Write([]byte("falla simulada por el falso"))
}
