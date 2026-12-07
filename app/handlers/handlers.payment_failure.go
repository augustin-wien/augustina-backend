package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"

	"github.com/augustin-wien/augustina-backend/database"
	"github.com/augustin-wien/augustina-backend/ent"
	"github.com/augustin-wien/augustina-backend/utils"
	"github.com/go-chi/chi/v5"
)

var (
	orderCodePattern = regexp.MustCompile(`^\d{1,20}$`)
	eventIDPattern   = regexp.MustCompile(`^\d{1,9}$`)
)

type reportPaymentFailureRequest struct {
	OrderCode string `json:"orderCode"`
	EventID   string `json:"eventId"`
}

// ReportPaymentFailure godoc
//
//	 	@Summary 		Report a failed payment
//		@Description	Stores the EventId VivaWallet appended to the failure redirect on the unverified order
//		@Tags			Orders
//		@Accept			json
//		@Param			body body reportPaymentFailureRequest true "Order code and EventId"
//		@Success		204
//		@Router			/orders/failure/ [post]
func ReportPaymentFailure(w http.ResponseWriter, r *http.Request) {
	var req reportPaymentFailureRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil {
		utils.ErrorJSON(w, errors.New("invalid request body"), http.StatusBadRequest)
		return
	}
	if !orderCodePattern.MatchString(req.OrderCode) || !eventIDPattern.MatchString(req.EventID) {
		utils.ErrorJSON(w, errors.New("invalid orderCode or eventId"), http.StatusBadRequest)
		return
	}
	eventID, _ := strconv.Atoi(req.EventID)

	updated, err := database.Db.SetOrderPaymentFailure(req.OrderCode, eventID)
	if err != nil {
		utils.ErrorJSON(w, errors.New("storing the payment failure failed"), http.StatusInternalServerError)
		return
	}
	if !updated {
		utils.ErrorJSON(w, errors.New("no unverified order with this order code"), http.StatusNotFound)
		return
	}

	log.Infow("ReportPaymentFailure: payment failed at VivaWallet", "order_code", req.OrderCode, "event_id", eventID)
	w.WriteHeader(http.StatusNoContent)
}

type paymentFailureResponse struct {
	EventID   *int `json:"eventId"`
	Retryable bool `json:"retryable"`
}

// unverifiedOrderByCode returns the unverified order with this order code, or the HTTP
// status to answer with when there is none.
func unverifiedOrderByCode(orderCode string) (database.Order, int, error) {
	if !orderCodePattern.MatchString(orderCode) {
		return database.Order{}, http.StatusBadRequest, errors.New("invalid orderCode")
	}
	order, err := database.Db.GetOrderByOrderCode(orderCode)
	if err != nil {
		if ent.IsNotFound(err) {
			return order, http.StatusNotFound, errors.New("order not found")
		}
		return order, http.StatusInternalServerError, errors.New("loading the order failed")
	}
	if order.Verified {
		return order, http.StatusConflict, errors.New("order is already paid")
	}
	return order, http.StatusOK, nil
}

// GetPaymentFailure godoc
//
//	 	@Summary 		Get a failed payment
//		@Description	Returns the EventId VivaWallet reported for the last failed payment attempt of an unverified order, and whether it can be paid again
//		@Tags			Orders
//		@Produce		json
//		@Param			orderCode path string true "Order code"
//		@Success		200 {object} paymentFailureResponse
//		@Router			/orders/failure/{orderCode}/ [get]
func GetPaymentFailure(w http.ResponseWriter, r *http.Request) {
	order, status, err := unverifiedOrderByCode(chi.URLParam(r, "orderCode"))
	if err != nil {
		utils.ErrorJSON(w, err, status)
		return
	}

	response := paymentFailureResponse{Retryable: true}
	if order.PaymentEventID.Valid {
		eventID := int(order.PaymentEventID.Int64)
		response.EventID = &eventID
	}
	if err := utils.WriteJSON(w, http.StatusOK, response); err != nil {
		log.Error("GetPaymentFailure: ", err)
	}
}

// RetryPaymentOrder godoc
//
//	 	@Summary 		Pay a failed order again
//		@Description	Creates a new payment order with the items of an unverified order and returns its Smart Checkout URL
//		@Tags			Orders
//		@Produce		json
//		@Param			orderCode path string true "Order code"
//		@Success		200 {object} createOrderResponse
//		@Router			/orders/failure/{orderCode}/retry/ [post]
func RetryPaymentOrder(w http.ResponseWriter, r *http.Request) {
	order, status, err := unverifiedOrderByCode(chi.URLParam(r, "orderCode"))
	if err != nil {
		utils.ErrorJSON(w, err, status)
		return
	}

	vendor, err := database.Db.GetVendor(order.Vendor)
	if err != nil || !vendor.LicenseID.Valid || vendor.IsDeleted {
		utils.ErrorJSON(w, errors.New("vendor of the order not found"), http.StatusNotFound)
		return
	}

	requestData := createOrderRequest{
		User:              order.User.String,
		VendorLicenseID:   vendor.LicenseID.String,
		CustomerEmail:     order.CustomerEmail,
		Newsletter:        order.Newsletter,
		GiftRecipientName: order.GiftRecipientName,
		GiftMessage:       order.GiftMessage,
	}
	// License items are added again by createPaymentOrder, so only the items the customer chose are copied
	for _, entry := range order.Entries {
		if entry.IsSale {
			requestData.Entries = append(requestData.Entries, createOrderRequestEntry{Item: entry.Item, Quantity: entry.Quantity})
		}
	}

	checkoutURL, status, err := createPaymentOrder(requestData)
	if err != nil {
		utils.ErrorJSON(w, err, status)
		return
	}

	log.Infow("RetryPaymentOrder: created a new payment order for a failed one", "order_code", order.OrderCode.String)
	if err := utils.WriteJSON(w, http.StatusOK, createOrderResponse{SmartCheckoutURL: checkoutURL}); err != nil {
		log.Error("RetryPaymentOrder: ", err)
	}
}
