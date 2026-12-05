package fakeapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"compras-remotas/internal/dispenser/batidos"
	"compras-remotas/internal/dispenser/snacks"
)

func NewAdmin(batidos *Batidos, snacks *Snacks, mp *MercadoPago) http.Handler {
	return &adminHandler{batidos: batidos, snacks: snacks, mp: mp}
}

const adminMaxBodyBytes = 64 << 10

const (
	adminBatidosGoodsPath      = "/admin/batidos/goods"
	adminBatidosOfflinePath    = "/admin/batidos/offline"
	adminBatidosAbnormalPath   = "/admin/batidos/abnormal"
	adminBatidosOutOfStockPath = "/admin/batidos/out_of_stock"
	adminBatidosAdvancePath    = "/admin/batidos/advance"
	adminSnacksDevicePath      = "/admin/snacks/device"
	adminSnacksSlotPath        = "/admin/snacks/slot"
	adminSnacksOrderPath       = "/admin/snacks/order"
	adminBatidosBehaviorPath   = "/admin/batidos/behavior"
	adminBatidosFailPath       = "/admin/batidos/fail"
	adminBatidosCallbackPath   = "/admin/batidos/callback"
	adminSnacksBehaviorPath    = "/admin/snacks/behavior"
	adminSnacksFailPath        = "/admin/snacks/fail"
	adminSnacksCallbackPath    = "/admin/snacks/callback"
	adminMPPayPath             = "/admin/mercadopago/pay"
	adminMPExpirePath          = "/admin/mercadopago/expire"
	adminMPNotifyPath          = "/admin/mercadopago/notify"
)

type adminHandler struct {
	batidos *Batidos
	snacks  *Snacks
	mp      *MercadoPago
}

func (a *adminHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		respondAdminError(w, http.StatusMethodNotAllowed, "la administración sólo admite POST")
		return
	}

	switch r.URL.Path {
	case adminBatidosGoodsPath:
		a.setBatidosGoods(w, r)
	case adminBatidosOfflinePath:
		a.setBatidosOffline(w, r)
	case adminBatidosAbnormalPath:
		a.setBatidosAbnormal(w, r)
	case adminBatidosOutOfStockPath:
		a.setBatidosOutOfStock(w, r)
	case adminBatidosAdvancePath:
		a.advanceBatidos(w, r)
	case adminSnacksDevicePath:
		a.setSnacksDevice(w, r)
	case adminSnacksSlotPath:
		a.setSnacksSlot(w, r)
	case adminSnacksOrderPath:
		a.setSnacksOrder(w, r)
	case adminBatidosBehaviorPath:
		a.setBehavior(w, r, a.batidos.SetBehavior)
	case adminSnacksBehaviorPath:
		a.setBehavior(w, r, a.snacks.SetBehavior)
	case adminBatidosFailPath:
		a.failBatidos(w, r)
	case adminSnacksFailPath:
		a.failSnacks(w, r)
	case adminBatidosCallbackPath:
		a.sendBatidosCallback(w, r)
	case adminSnacksCallbackPath:
		a.sendSnacksCallback(w, r)
	case adminMPPayPath:
		a.mpAction(w, r, func(ref string, body mpAdminBody) (string, error) { return a.mp.Pay(ref, body.AmountCents) })
	case adminMPExpirePath:
		a.mpAction(w, r, func(ref string, _ mpAdminBody) (string, error) { return a.mp.Expire(ref) })
	case adminMPNotifyPath:
		a.mpAction(w, r, func(ref string, _ mpAdminBody) (string, error) { return ref, nil })
	default:
		respondAdminError(w, http.StatusNotFound, "ruta de administración desconocida")
	}
}

type batidosGoodsBody struct {
	DeviceID string `json:"device_id"`
	Goods    []struct {
		ID      string `json:"id"`
		Listing bool   `json:"listing"`
		SoldOut int    `json:"sold_out"`
	} `json:"goods"`
}

func (a *adminHandler) setBatidosGoods(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeAdmin[batidosGoodsBody](w, r)
	if !ok {
		return
	}

	if err := requireDeviceID(body.DeviceID); err != nil {
		respondAdminError(w, http.StatusBadRequest, err.Error())
		return
	}

	if body.Goods == nil {
		respondAdminError(w, http.StatusBadRequest, "hace falta el array goods (vacío para dejar el dispositivo sin productos)")
		return
	}

	goods := make([]batidos.DeviceGoods, 0, len(body.Goods))
	for position, item := range body.Goods {
		if item.ID == "" {
			respondAdminError(w, http.StatusBadRequest, fmt.Sprintf("el producto %d no tiene id", position+1))
			return
		}

		goods = append(goods, batidos.DeviceGoods{ID: item.ID, Listing: item.Listing, SoldOut: item.SoldOut})
	}

	a.batidos.SetDeviceGoods(body.DeviceID, goods)
	respondAdminOK(w)
}

type batidosOfflineBody struct {
	DeviceID string `json:"device_id"`
	Offline  bool   `json:"offline"`
}

func (a *adminHandler) setBatidosOffline(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeAdmin[batidosOfflineBody](w, r)
	if !ok {
		return
	}

	if err := requireDeviceID(body.DeviceID); err != nil {
		respondAdminError(w, http.StatusBadRequest, err.Error())
		return
	}

	if !body.Offline {
		respondAdminError(w, http.StatusNotImplemented, "el falso de batidos no puede volver a poner el dispositivo en línea: no existe un setter para eso")
		return
	}

	a.batidos.SetDeviceOffline(body.DeviceID)
	respondAdminOK(w)
}

type batidosAbnormalBody struct {
	DeviceID string `json:"device_id"`
	Abnormal bool   `json:"abnormal"`
}

func (a *adminHandler) setBatidosAbnormal(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeAdmin[batidosAbnormalBody](w, r)
	if !ok {
		return
	}

	if err := requireDeviceID(body.DeviceID); err != nil {
		respondAdminError(w, http.StatusBadRequest, err.Error())
		return
	}

	if !body.Abnormal {
		respondAdminError(w, http.StatusNotImplemented, "el falso de batidos no puede volver a marcar el dispositivo como normal: no existe un setter para eso")
		return
	}

	a.batidos.SetDeviceAbnormal(body.DeviceID)
	respondAdminOK(w)
}

type batidosOutOfStockBody struct {
	DeviceID   string `json:"device_id"`
	OutOfStock bool   `json:"out_of_stock"`
}

func (a *adminHandler) setBatidosOutOfStock(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeAdmin[batidosOutOfStockBody](w, r)
	if !ok {
		return
	}

	if err := requireDeviceID(body.DeviceID); err != nil {
		respondAdminError(w, http.StatusBadRequest, err.Error())
		return
	}

	if !body.OutOfStock {
		respondAdminError(w, http.StatusNotImplemented, "el falso de batidos no puede volver a marcar el dispositivo con insumos: no existe un setter para eso")
		return
	}

	a.batidos.SetDeviceOutOfStock(body.DeviceID)
	respondAdminOK(w)
}

type batidosAdvanceBody struct {
	Code   string `json:"code"`
	Status *int   `json:"status"`
}

func (a *adminHandler) advanceBatidos(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeAdmin[batidosAdvanceBody](w, r)
	if !ok {
		return
	}

	if body.Code == "" {
		respondAdminError(w, http.StatusBadRequest, "hace falta el código de canje (code)")
		return
	}

	if body.Status == nil {
		respondAdminError(w, http.StatusBadRequest, "hace falta el estado de la orden (status)")
		return
	}

	a.batidos.Advance(body.Code, *body.Status)
	respondAdminOK(w)
}

type snacksDeviceBody struct {
	Online        *bool `json:"online"`
	SellStatus    *int  `json:"sell_status"`
	FaultState    *int  `json:"fault_state"`
	LockType      *int  `json:"lock_type"`
	StockoutState *int  `json:"stockout_state"`
}

func (a *adminHandler) setSnacksDevice(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeAdmin[snacksDeviceBody](w, r)
	if !ok {
		return
	}

	if body.Online == nil && body.SellStatus == nil && body.FaultState == nil && body.LockType == nil && body.StockoutState == nil {
		respondAdminError(w, http.StatusBadRequest, "hace falta al menos un campo del dispositivo de snacks")
		return
	}

	if body.Online != nil {
		a.snacks.SetDeviceOnline(*body.Online)
	}
	if body.SellStatus != nil {
		a.snacks.SetSellStatus(snacks.SellStatus(*body.SellStatus))
	}
	if body.FaultState != nil {
		a.snacks.SetFaultState(snacks.FaultState(*body.FaultState))
	}
	if body.LockType != nil {
		a.snacks.SetLockType(snacks.LockType(*body.LockType))
	}
	if body.StockoutState != nil {
		a.snacks.SetStockoutState(snacks.StockoutState(*body.StockoutState))
	}

	respondAdminOK(w)
}

type snacksSlotBody struct {
	SlotNo     string `json:"slot_no"`
	Stock      *int   `json:"stock"`
	SlotStatus *int   `json:"slot_status"`
}

func (a *adminHandler) setSnacksSlot(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeAdmin[snacksSlotBody](w, r)
	if !ok {
		return
	}

	if body.SlotNo == "" {
		respondAdminError(w, http.StatusBadRequest, "hace falta el número de ranura (slot_no)")
		return
	}

	if body.Stock == nil && body.SlotStatus == nil {
		respondAdminError(w, http.StatusBadRequest, "hace falta stock o slot_status")
		return
	}

	if body.Stock != nil {
		a.snacks.SetSlotStock(body.SlotNo, *body.Stock)
	}
	if body.SlotStatus != nil {
		a.snacks.SetSlotStatus(body.SlotNo, snacks.SlotStatus(*body.SlotStatus))
	}

	respondAdminOK(w)
}

type snacksOrderBody struct {
	Status *int    `json:"status"`
	Name   *string `json:"name"`
	Empty  *bool   `json:"empty"`
}

func (a *adminHandler) setSnacksOrder(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeAdmin[snacksOrderBody](w, r)
	if !ok {
		return
	}

	if body.Empty != nil {
		if body.Status != nil || body.Name != nil {
			respondAdminError(w, http.StatusBadRequest, "empty no se combina con status ni con name")
			return
		}

		a.snacks.SetOrdersEmpty(*body.Empty)
		respondAdminOK(w)
		return
	}

	if body.Status == nil || body.Name == nil {
		respondAdminError(w, http.StatusBadRequest, "hace falta status y name, o empty")
		return
	}

	a.snacks.SetOrderStatus(*body.Status, *body.Name)
	respondAdminOK(w)
}

type behaviorBody struct {
	Outcome   string `json:"outcome"`
	DelayMS   int    `json:"delay_ms"`
	Duplicate bool   `json:"duplicate"`
}

func (a *adminHandler) setBehavior(w http.ResponseWriter, r *http.Request, apply func(Behavior)) {
	body, ok := decodeAdmin[behaviorBody](w, r)
	if !ok {
		return
	}

	outcome, err := ParseOutcome(body.Outcome)
	if err != nil {
		respondAdminError(w, http.StatusBadRequest, err.Error())
		return
	}

	if body.DelayMS < 0 {
		respondAdminError(w, http.StatusBadRequest, "delay_ms no puede ser negativo")
		return
	}

	apply(Behavior{Outcome: outcome, Delay: time.Duration(body.DelayMS) * time.Millisecond, Duplicate: body.Duplicate})
	respondAdminOK(w)
}

type faultBody struct {
	Op    string `json:"op"`
	Mode  string `json:"mode"`
	Count int    `json:"count"`
}

func parseFault(body faultBody) (FaultMode, int, error) {
	mode, err := ParseFaultMode(body.Mode)
	if err != nil {
		return "", 0, err
	}

	count := body.Count
	if count == 0 {
		count = 1
	}
	if count < 0 {
		return "", 0, errors.New("count no puede ser negativo")
	}

	return mode, count, nil
}

func (a *adminHandler) failBatidos(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeAdmin[faultBody](w, r)
	if !ok {
		return
	}

	if body.Op != BatidosOpCampaign && body.Op != BatidosOpProduce {
		respondAdminError(w, http.StatusBadRequest, fmt.Sprintf("op debe ser %q o %q", BatidosOpCampaign, BatidosOpProduce))
		return
	}

	mode, count, err := parseFault(body)
	if err != nil {
		respondAdminError(w, http.StatusBadRequest, err.Error())
		return
	}

	a.batidos.FailNext(body.Op, mode, count)
	respondAdminOK(w)
}

func (a *adminHandler) failSnacks(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeAdmin[faultBody](w, r)
	if !ok {
		return
	}

	if body.Op != "" && body.Op != SnacksOpShipment {
		respondAdminError(w, http.StatusBadRequest, fmt.Sprintf("op debe ser %q o vacío", SnacksOpShipment))
		return
	}

	mode, count, err := parseFault(body)
	if err != nil {
		respondAdminError(w, http.StatusBadRequest, err.Error())
		return
	}

	a.snacks.FailNext(mode, count)
	respondAdminOK(w)
}

type batidosCallbackAdminBody struct {
	Code string `json:"code"`
}

func (a *adminHandler) sendBatidosCallback(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeAdmin[batidosCallbackAdminBody](w, r)
	if !ok {
		return
	}

	if body.Code == "" {
		respondAdminError(w, http.StatusBadRequest, "hace falta el código de canje (code)")
		return
	}

	delivery, err := a.batidos.SendCallback(body.Code)
	if err != nil {
		respondAdminError(w, http.StatusConflict, err.Error())
		return
	}

	respondAdmin(w, http.StatusOK, map[string]any{"ok": true, "callback": deliveryPayload(delivery)})
}

type snacksCallbackAdminBody struct {
	PaymentOrderID string `json:"payment_order_id"`
	Status         *int   `json:"status"`
	Reason         string `json:"reason"`
}

func (a *adminHandler) sendSnacksCallback(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeAdmin[snacksCallbackAdminBody](w, r)
	if !ok {
		return
	}

	if body.PaymentOrderID == "" {
		respondAdminError(w, http.StatusBadRequest, "hace falta el id de la orden (payment_order_id)")
		return
	}

	if body.Status == nil {
		respondAdminError(w, http.StatusBadRequest, "hace falta el resultado del despacho (status: 1 entregado, 0 fallido)")
		return
	}

	delivery, err := a.snacks.SendCallback(body.PaymentOrderID, *body.Status, body.Reason)
	if err != nil {
		respondAdminError(w, http.StatusConflict, err.Error())
		return
	}

	respondAdmin(w, http.StatusOK, map[string]any{"ok": true, "callback": deliveryPayload(delivery)})
}

func deliveryPayload(delivery CallbackDelivery) map[string]any {
	payload := map[string]any{"sent": delivery.Error == "", "http_status": delivery.HTTPStatus}
	if delivery.Error != "" {
		payload["error"] = delivery.Error
	}
	return payload
}

type mpAdminBody struct {
	Order       string `json:"order"`
	AmountCents int64  `json:"amount_cents"`
}

func (a *adminHandler) mpAction(w http.ResponseWriter, r *http.Request, action func(string, mpAdminBody) (string, error)) {
	if a.mp == nil {
		respondAdminError(w, http.StatusNotFound, "el Mercado Pago falso no está activo")
		return
	}

	body, ok := decodeAdmin[mpAdminBody](w, r)
	if !ok {
		return
	}

	if body.Order == "" {
		respondAdminError(w, http.StatusBadRequest, "hace falta la orden (order): el id ORD… o el external_reference")
		return
	}

	if body.AmountCents < 0 {
		respondAdminError(w, http.StatusBadRequest, "amount_cents no puede ser negativo")
		return
	}

	orderID, err := action(body.Order, body)
	if err != nil {
		status := http.StatusConflict
		if errors.Is(err, errMPNotFound) {
			status = http.StatusNotFound
		}
		respondAdminError(w, status, err.Error())
		return
	}

	delivery, err := a.mp.Notify(orderID)
	if err != nil {
		respondAdminError(w, http.StatusInternalServerError, err.Error())
		return
	}

	respondAdmin(w, http.StatusOK, map[string]any{"ok": true, "order_id": orderID, "webhook": delivery})
}

func decodeAdmin[T any](w http.ResponseWriter, r *http.Request) (T, bool) {
	var body T

	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, adminMaxBodyBytes))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&body); err != nil {
		respondAdminError(w, http.StatusBadRequest, fmt.Sprintf("el cuerpo de la administración no es un JSON válido: %v", err))
		return body, false
	}

	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		respondAdminError(w, http.StatusBadRequest, "el cuerpo de la administración debe ser un único objeto JSON")
		return body, false
	}

	return body, true
}

func requireDeviceID(deviceID string) error {
	if deviceID == "" {
		return errors.New("hace falta el identificador del dispositivo (device_id)")
	}

	return nil
}

func respondAdminOK(w http.ResponseWriter) {
	respondAdmin(w, http.StatusOK, map[string]any{"ok": true})
}

func respondAdminError(w http.ResponseWriter, status int, message string) {
	respondAdmin(w, status, map[string]any{"ok": false, "error": message})
}

func respondAdmin(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)

	_ = json.NewEncoder(w).Encode(payload)
}
