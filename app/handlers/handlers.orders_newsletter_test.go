package handlers

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/augustin-wien/augustina-backend/database"
	"github.com/augustin-wien/augustina-backend/ent"
	entsubscriber "github.com/augustin-wien/augustina-backend/ent/newslettersubscriber"
	entorder "github.com/augustin-wien/augustina-backend/ent/order"
	"github.com/augustin-wien/augustina-backend/keycloak"
	"github.com/augustin-wien/augustina-backend/mailer"
	"github.com/augustin-wien/augustina-backend/utils"
	"github.com/stretchr/testify/require"
	"gopkg.in/guregu/null.v4"
)

// createTestOrder posts an order and returns it as stored in the database. Without
// VivaWallet every order gets the order code "0", which is unique, so it is cleared to
// allow several orders per test.
func createTestOrder(t *testing.T, req createOrderRequest) database.Order {
	utils.TestRequest(t, r, "POST", "/api/orders/", req, 200)
	id, err := database.Db.EntClient.Order.Query().Order(ent.Desc(entorder.FieldID)).FirstID(context.Background())
	require.NoError(t, err)
	require.NoError(t, database.Db.EntClient.Order.UpdateOneID(id).ClearOrderCode().Exec(context.Background()))
	order, err := database.Db.GetOrderByID(id)
	require.NoError(t, err)
	return order
}

// setNewsletterEnabled switches the opt-in on or off through the settings API
func setNewsletterEnabled(t *testing.T, enabled bool) {
	putSettingsFields(t, map[string]string{"NewsletterEnabled": strconv.FormatBool(enabled)}, 200)

	res := utils.TestRequest(t, r, "GET", "/api/settings/", nil, 200)
	var public map[string]map[string]any
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &public))
	require.Equal(t, enabled, public["Settings"]["NewsletterEnabled"])
}

func TestOrderNewsletterOptIn(t *testing.T) {
	mutex_test.Lock()
	defer mutex_test.Unlock()

	require.NoError(t, database.Db.InitEmptyTestDb())
	t.Cleanup(func() { _ = database.Db.InitEmptyTestDb() })
	vendorLicenseID := "testnewsletter"
	createTestVendor(t, vendorLicenseID)
	setMaxOrderAmount(t, 100000)

	customerEmail := "newsletter_optin@example.com"
	_ = keycloak.KeycloakClient.DeleteUser(customerEmail)
	defer keycloak.KeycloakClient.DeleteUser(customerEmail)

	itemWithLicense, _ := CreateTestItemWithLicense(t)
	itemWithLicenseID, _ := strconv.Atoi(itemWithLicense)
	normalItemID, _ := strconv.Atoi(CreateTestItem(t, "Newsletter normal item", 20, "", ""))

	// The opt-in is off by default and then ignored
	disabledOrder := createTestOrder(t, createOrderRequest{
		Entries:         []createOrderRequestEntry{{Item: itemWithLicenseID, Quantity: 1}},
		VendorLicenseID: vendorLicenseID,
		CustomerEmail:   null.StringFrom(customerEmail),
		Newsletter:      true,
	})
	require.False(t, disabledOrder.Newsletter)
	setNewsletterEnabled(t, true)

	// The opt-in is only kept for digital items, which require a customer email
	normalOrder := createTestOrder(t, createOrderRequest{
		Entries:         []createOrderRequestEntry{{Item: normalItemID, Quantity: 1}},
		VendorLicenseID: vendorLicenseID,
		CustomerEmail:   null.StringFrom(customerEmail),
		Newsletter:      true,
	})
	require.False(t, normalOrder.Newsletter)

	withoutOptIn := createTestOrder(t, createOrderRequest{
		Entries:         []createOrderRequestEntry{{Item: itemWithLicenseID, Quantity: 1}},
		VendorLicenseID: vendorLicenseID,
		CustomerEmail:   null.StringFrom(customerEmail),
	})
	require.False(t, withoutOptIn.Newsletter)

	require.NoError(t, database.Db.VerifyOrderAndCreatePayments(withoutOptIn.ID, 48))
	_, err := newsletterSubscriberByEmail(customerEmail)
	require.True(t, ent.IsNotFound(err))

	withOptIn := createTestOrder(t, createOrderRequest{
		Entries:         []createOrderRequestEntry{{Item: itemWithLicenseID, Quantity: 1}},
		VendorLicenseID: vendorLicenseID,
		CustomerEmail:   null.StringFrom(customerEmail),
		Newsletter:      true,
	})
	require.True(t, withOptIn.Newsletter)

	require.NoError(t, database.Db.VerifyOrderAndCreatePayments(withOptIn.ID, 48))

	// The opt-in only counts once confirmed through the double opt-in mail
	sub, err := newsletterSubscriberByEmail(customerEmail)
	require.NoError(t, err)
	require.Equal(t, database.NewsletterPending, sub.Status)
	require.Equal(t, database.NewsletterSourceCheckout, sub.Source)
	require.Nil(t, sub.ConfirmedAt)

	utils.TestRequest(t, r, "POST", "/api/newsletter/confirm/", newsletterTokenRequest{Token: sub.Token}, 200)
	sub, err = newsletterSubscriberByEmail(customerEmail)
	require.NoError(t, err)
	require.Equal(t, database.NewsletterConfirmed, sub.Status)
	require.NotNil(t, sub.ConfirmedAt)
}

func newsletterSubscriberByEmail(email string) (*ent.NewsletterSubscriber, error) {
	return database.Db.EntClient.NewsletterSubscriber.Query().
		Where(entsubscriber.Email(email)).
		Only(context.Background())
}

// A PDF purchase creates no customer record, the opt-in still starts the double opt-in
func TestOrderNewsletterOptInPDF(t *testing.T) {
	mutex_test.Lock()
	defer mutex_test.Unlock()

	require.NoError(t, database.Db.InitEmptyTestDb())
	t.Cleanup(func() { _ = database.Db.InitEmptyTestDb() })
	vendorLicenseID := "testnewsletterpdf"
	createTestVendor(t, vendorLicenseID)
	setMaxOrderAmount(t, 100000)
	setNewsletterEnabled(t, true)

	origBuild := database.BuildEmailRequestFromTemplate
	origSend := mailer.Send
	defer func() {
		database.BuildEmailRequestFromTemplate = origBuild
		mailer.Send = origSend
	}()
	database.BuildEmailRequestFromTemplate = func(name string, to []string, data interface{}) (*mailer.EmailRequest, error) {
		return mailer.NewRequest(to, name, "body")
	}
	mailer.Send = func(r *mailer.EmailRequest) (bool, error) { return true, nil }

	pdfID, err := database.Db.CreatePDF(database.PDF{Path: "testfile.pdf", Timestamp: time.Now()})
	require.NoError(t, err)
	licenseID, err := database.Db.CreateItem(database.Item{Name: "newsletter-license-pdf", Description: "license pdf", Price: 1, IsLicenseItem: true, IsPDFItem: true, PDF: null.IntFrom(pdfID), Type: "license_item"})
	require.NoError(t, err)
	itemID, err := database.Db.CreateItem(database.Item{Name: "newsletter-item-pdf", Description: "main item", Price: 200, LicenseItem: null.IntFrom(int64(licenseID)), Type: "issue"})
	require.NoError(t, err)

	customerEmail := "newsletter_pdf@example.com"
	order := createTestOrder(t, createOrderRequest{
		Entries:         []createOrderRequestEntry{{Item: itemID, Quantity: 1}},
		VendorLicenseID: vendorLicenseID,
		CustomerEmail:   null.StringFrom(customerEmail),
		Newsletter:      true,
	})
	require.NoError(t, database.Db.VerifyOrderAndCreatePayments(order.ID, 48))

	sub, err := newsletterSubscriberByEmail(customerEmail)
	require.NoError(t, err)
	require.Equal(t, database.NewsletterPending, sub.Status)
	_, err = database.Db.GetCustomerByEmail(customerEmail)
	require.True(t, ent.IsNotFound(err), "a newsletter sign-up creates no customer")
}

func TestListOrderStatistics(t *testing.T) {
	mutex_test.Lock()
	defer mutex_test.Unlock()

	require.NoError(t, database.Db.InitEmptyTestDb())
	t.Cleanup(func() { _ = database.Db.InitEmptyTestDb() })
	vendorLicenseID := "testorderstatistics"
	createTestVendor(t, vendorLicenseID)
	setMaxOrderAmount(t, 100000)
	itemID, _ := strconv.Atoi(CreateTestItem(t, "Statistics item", 20, "", ""))

	var orders []database.Order
	for range 3 {
		orders = append(orders, createTestOrder(t, createOrderRequest{
			Entries:         []createOrderRequestEntry{{Item: itemID, Quantity: 1}},
			VendorLicenseID: vendorLicenseID,
		}))
	}
	require.NoError(t, database.Db.VerifyOrderAndCreatePayments(orders[0].ID, 48))
	require.NoError(t, database.Db.InvalidateOrder(orders[1].ID))

	res := utils.TestRequestWithAuth(t, r, "GET", "/api/orders/statistics/", nil, 200, adminUserToken)
	var stats database.OrderStatistics
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &stats))
	require.Equal(t, database.OrderStatistics{Started: 3, Completed: 1, Abandoned: 1, Open: 1}, stats)

	from := url.QueryEscape(time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	res = utils.TestRequestWithAuth(t, r, "GET", "/api/orders/statistics/?from="+from, nil, 200, adminUserToken)
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &stats))
	require.Equal(t, database.OrderStatistics{}, stats)

	utils.TestRequest(t, r, "GET", "/api/orders/statistics/", nil, 401)
}
