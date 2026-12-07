package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/augustin-wien/augustina-backend/config"
	"github.com/augustin-wien/augustina-backend/database"
	"github.com/augustin-wien/augustina-backend/utils"
	"github.com/stretchr/testify/require"
	"gopkg.in/guregu/null.v4"
)

func TestReportPaymentFailure(t *testing.T) {
	mutex_test.Lock()
	defer mutex_test.Unlock()

	tests := []struct {
		name     string
		body     any
		verified bool
		status   int
		stored   bool
	}{
		{name: "stores the EventId", body: reportPaymentFailureRequest{OrderCode: "5555555555", EventID: "12005"}, status: http.StatusNoContent, stored: true},
		{name: "ignores a verified order", body: reportPaymentFailureRequest{OrderCode: "5555555555", EventID: "12005"}, verified: true, status: http.StatusNotFound},
		{name: "unknown order code", body: reportPaymentFailureRequest{OrderCode: "4444444444", EventID: "12005"}, status: http.StatusNotFound},
		{name: "non numeric EventId", body: reportPaymentFailureRequest{OrderCode: "5555555555", EventID: "12005x"}, status: http.StatusBadRequest},
		{name: "missing order code", body: reportPaymentFailureRequest{EventID: "12005"}, status: http.StatusBadRequest},
		{name: "invalid body", body: "not an object", status: http.StatusBadRequest},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.NoError(t, database.Db.InitEmptyTestDb())

			createTestVendor(t, "testpaymentfailure")
			vendor, err := database.Db.GetVendorByLicenseID("testpaymentfailure")
			require.NoError(t, err)
			orderID, err := database.Db.CreateOrder(database.Order{
				OrderCode: null.StringFrom("5555555555"),
				Vendor:    vendor.ID,
				Timestamp: time.Now(),
			})
			require.NoError(t, err)
			if tt.verified {
				require.NoError(t, database.Db.VerifyOrderAndCreatePayments(orderID, 0))
			}

			utils.TestRequest(t, r, "POST", "/api/orders/failure/", tt.body, tt.status)

			order, err := database.Db.GetOrderByOrderCode("5555555555")
			require.NoError(t, err)
			if tt.stored {
				require.Equal(t, null.IntFrom(12005), order.PaymentEventID)
				require.True(t, order.PaymentFailedAt.Valid)
			} else {
				require.False(t, order.PaymentEventID.Valid)
				require.False(t, order.PaymentFailedAt.Valid)
			}
		})
	}
}

func TestPaymentFailureRetry(t *testing.T) {
	mutex_test.Lock()
	defer mutex_test.Unlock()
	require.NoError(t, database.Db.InitEmptyTestDb())

	startSweepViva(t)
	config.Config.Development = false

	v, _ := sweepVendor(t)
	item := sweepItem(t, "normal_item")
	license, err := database.Db.CreateItem(database.Item{Name: "Retry License", Description: "Test item", Price: 100, Type: "license_item", IsLicenseItem: true})
	require.NoError(t, err)
	digital, err := database.Db.CreateItem(database.Item{Name: "Retry Digital", Description: "Test item", Price: 300, Type: "online_issue", LicenseGroup: null.StringFrom("retry_digital"), LicenseItem: null.IntFrom(int64(license))})
	require.NoError(t, err)

	createOrder := func(body string) string {
		res := utils.TestRequestStr(t, r, "POST", "/api/orders/", body, http.StatusOK)
		var resp createOrderResponse
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &resp))
		u, err := url.Parse(resp.SmartCheckoutURL)
		require.NoError(t, err)
		return u.Query().Get("s")
	}
	failureInfo := func(orderCode string) paymentFailureResponse {
		res := utils.TestRequest(t, r, "GET", "/api/orders/failure/"+orderCode+"/", nil, http.StatusOK)
		var info paymentFailureResponse
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &info))
		return info
	}

	orderCode := createOrder(fmt.Sprintf(`{"Entries":[{"Item":%d,"Quantity":2},{"Item":%d,"Quantity":1}],"VendorLicenseID":%q,"CustomerEmail":"buyer@example.com","GiftMessage":"Alles Gute"}`, item, digital, v.LicenseID.String))

	t.Run("no EventId before VivaWallet reports one", func(t *testing.T) {
		info := failureInfo(orderCode)
		require.Nil(t, info.EventID)
		require.True(t, info.Retryable)
	})

	t.Run("failure webhook stores the EventId", func(t *testing.T) {
		utils.TestRequestStr(t, r, "POST", "/api/webhooks/vivawallet/failure/",
			fmt.Sprintf(`{"EventData":{"OrderCode":%s,"TransactionId":"tx-failed","ResponseEventId":10051,"StatusId":"E"}}`, orderCode), http.StatusOK)
		info := failureInfo(orderCode)
		require.NotNil(t, info.EventID)
		require.Equal(t, 10051, *info.EventID)
	})

	t.Run("retry creates a new order with the same items", func(t *testing.T) {
		res := utils.TestRequest(t, r, "POST", "/api/orders/failure/"+orderCode+"/retry/", nil, http.StatusOK)
		var resp createOrderResponse
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &resp))
		u, err := url.Parse(resp.SmartCheckoutURL)
		require.NoError(t, err)
		newCode := u.Query().Get("s")
		require.NotEqual(t, orderCode, newCode)

		old, err := database.Db.GetOrderByOrderCode(orderCode)
		require.NoError(t, err)
		retried, err := database.Db.GetOrderByOrderCode(newCode)
		require.NoError(t, err)
		require.False(t, retried.Verified)
		require.False(t, retried.PaymentEventID.Valid)
		require.Equal(t, old.Vendor, retried.Vendor)
		require.Equal(t, "buyer@example.com", retried.CustomerEmail.String)
		require.Equal(t, "Alles Gute", retried.GiftMessage)
		require.Equal(t, old.GetTotal(), retried.GetTotal())

		quantities := func(o database.Order) map[int]int {
			m := map[int]int{}
			for _, e := range o.Entries {
				m[e.Item] += e.Quantity
			}
			return m
		}
		require.Equal(t, map[int]int{item: 2, digital: 1, license: 1}, quantities(retried))
	})

	t.Run("a paid order cannot be retried", func(t *testing.T) {
		paidCode := createOrder(fmt.Sprintf(`{"Entries":[{"Item":%d,"Quantity":1}],"VendorLicenseID":%q}`, item, v.LicenseID.String))
		paid, err := database.Db.GetOrderByOrderCode(paidCode)
		require.NoError(t, err)
		require.NoError(t, database.Db.VerifyOrderAndCreatePayments(paid.ID, 0))

		utils.TestRequest(t, r, "GET", "/api/orders/failure/"+paidCode+"/", nil, http.StatusConflict)
		utils.TestRequest(t, r, "POST", "/api/orders/failure/"+paidCode+"/retry/", nil, http.StatusConflict)
	})

	t.Run("unknown and invalid order codes", func(t *testing.T) {
		utils.TestRequest(t, r, "GET", "/api/orders/failure/4444444444/", nil, http.StatusNotFound)
		utils.TestRequest(t, r, "POST", "/api/orders/failure/4444444444/retry/", nil, http.StatusNotFound)
		utils.TestRequest(t, r, "GET", "/api/orders/failure/abc/", nil, http.StatusBadRequest)
		utils.TestRequest(t, r, "POST", "/api/orders/failure/abc/retry/", nil, http.StatusBadRequest)
	})
}

func TestReportPaymentFailureValidation(t *testing.T) {
	mutex_test.Lock()
	defer mutex_test.Unlock()
	require.NoError(t, database.Db.InitEmptyTestDb())

	for name, body := range map[string]string{
		"EventId longer than nine digits": `{"orderCode":"5555555555","eventId":"1234567890"}`,
		"order code longer than 20 digits": `{"orderCode":"123456789012345678901","eventId":"12005"}`,
		"non numeric order code":           `{"orderCode":"55555x","eventId":"12005"}`,
		"numbers instead of strings":       `{"orderCode":5555555555,"eventId":12005}`,
		"body over 1 KiB":                  `{"orderCode":"5555555555","eventId":"12005","pad":"` + strings.Repeat("x", 1100) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			utils.TestRequestStr(t, r, "POST", "/api/orders/failure/", body, http.StatusBadRequest)
		})
	}
}

func TestPaymentFailureWebhook(t *testing.T) {
	mutex_test.Lock()
	defer mutex_test.Unlock()

	tests := []struct {
		name     string
		body     string
		verified bool
		status   int
		want     null.Int
	}{
		{name: "numeric EventId", body: `{"EventData":{"OrderCode":5555555555,"ResponseEventId":10051}}`, status: http.StatusOK, want: null.IntFrom(10051)},
		{name: "EventId as string", body: `{"EventData":{"OrderCode":"5555555555","ResponseEventId":"12005"}}`, status: http.StatusOK, want: null.IntFrom(12005)},
		{name: "null EventId", body: `{"EventData":{"OrderCode":5555555555,"ResponseEventId":null}}`, status: http.StatusOK},
		{name: "non numeric EventId", body: `{"EventData":{"OrderCode":5555555555,"ResponseEventId":"abc"}}`, status: http.StatusOK},
		{name: "missing order code", body: `{"EventData":{"ResponseEventId":10051}}`, status: http.StatusOK},
		{name: "unknown order code", body: `{"EventData":{"OrderCode":4444444444,"ResponseEventId":10051}}`, status: http.StatusOK},
		{name: "verified order is left alone", body: `{"EventData":{"OrderCode":5555555555,"ResponseEventId":10051}}`, verified: true, status: http.StatusOK},
		{name: "invalid payload", body: `{"EventData":`, status: http.StatusBadRequest},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.NoError(t, database.Db.InitEmptyTestDb())

			createTestVendor(t, "testfailurewebhook")
			vendor, err := database.Db.GetVendorByLicenseID("testfailurewebhook")
			require.NoError(t, err)
			orderID, err := database.Db.CreateOrder(database.Order{
				OrderCode: null.StringFrom("5555555555"),
				Vendor:    vendor.ID,
				Timestamp: time.Now(),
			})
			require.NoError(t, err)
			if tt.verified {
				require.NoError(t, database.Db.VerifyOrderAndCreatePayments(orderID, 0))
			}

			utils.TestRequestStr(t, r, "POST", "/api/webhooks/vivawallet/failure/", tt.body, tt.status)

			order, err := database.Db.GetOrderByOrderCode("5555555555")
			require.NoError(t, err)
			require.Equal(t, tt.want, order.PaymentEventID)
			require.Equal(t, tt.want.Valid, order.PaymentFailedAt.Valid)
		})
	}
}

func TestPaymentFailureRetryRefused(t *testing.T) {
	mutex_test.Lock()
	defer mutex_test.Unlock()
	require.NoError(t, database.Db.InitEmptyTestDb())

	startSweepViva(t)
	config.Config.Development = false
	item := sweepItem(t, "normal_item")

	t.Run("redirect EventId is returned", func(t *testing.T) {
		v, a := sweepVendor(t)
		_, code := sweepUnverifiedOrder(t, v, a, item)
		orderCode := strconv.FormatInt(code, 10)
		utils.TestRequest(t, r, "POST", "/api/orders/failure/", reportPaymentFailureRequest{OrderCode: orderCode, EventID: "2062"}, http.StatusNoContent)

		res := utils.TestRequest(t, r, "GET", "/api/orders/failure/"+orderCode+"/", nil, http.StatusOK)
		var info paymentFailureResponse
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &info))
		require.NotNil(t, info.EventID)
		require.Equal(t, 2062, *info.EventID)
		require.True(t, info.Retryable)
	})

	t.Run("blocked vendor", func(t *testing.T) {
		v, a := sweepVendor(t)
		_, code := sweepUnverifiedOrder(t, v, a, item)
		v.IsBlocked = true
		require.NoError(t, database.Db.UpdateVendor(v.ID, v))

		utils.TestRequest(t, r, "POST", fmt.Sprintf("/api/orders/failure/%d/retry/", code), nil, http.StatusForbidden)
	})

	t.Run("deleted vendor", func(t *testing.T) {
		v, a := sweepVendor(t)
		_, code := sweepUnverifiedOrder(t, v, a, item)
		require.NoError(t, database.Db.DeleteVendor(v.ID))

		utils.TestRequest(t, r, "POST", fmt.Sprintf("/api/orders/failure/%d/retry/", code), nil, http.StatusNotFound)
	})

	t.Run("order without sale entries", func(t *testing.T) {
		v, a := sweepVendor(t)
		buyer, err := database.Db.GetAccountTypeID("UserAnon")
		require.NoError(t, err)
		_, err = database.Db.CreateOrder(database.Order{
			Vendor: v.ID, OrderCode: null.StringFrom("8399999999"),
			Entries: []database.OrderEntry{{Item: item, Quantity: 1, Sender: buyer, Receiver: a.ID}},
		})
		require.NoError(t, err)

		utils.TestRequest(t, r, "POST", "/api/orders/failure/8399999999/retry/", nil, http.StatusBadRequest)
	})
}
