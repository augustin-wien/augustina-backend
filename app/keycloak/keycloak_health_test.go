package keycloak

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Nerzal/gocloak/v13"
	"github.com/augustin-wien/augustina-backend/health"
	"github.com/stretchr/testify/require"
)

// healthKeycloak is a fake Keycloak for the health checks
type healthKeycloak struct {
	loginStatus  int                 // status of the token endpoint, 0 for a token
	token        string              // access token, defaults to one with adminRoles
	adminRoles   []string            // realm-management roles in the token
	status       map[string]int      // admin API path -> status
	groups       map[string]bool     // existing group paths
	realmRoles   []string            // realm roles
	smtp         map[string]string   // SMTP settings of the realm
	clients      string              // JSON answer to the client lookup
	groupRoles   map[string][]string // group path -> realm roles mapped to it
	scope        string              // scope claim of the token
	userRequests int
}

func jwtWithClaims(t *testing.T, claims map[string]any) string {
	t.Helper()
	b, err := json.Marshal(claims)
	require.NoError(t, err)
	return "e30." + base64.RawURLEncoding.EncodeToString(b) + ".sig"
}

func (h *healthKeycloak) start(t *testing.T) *Keycloak {
	t.Helper()
	if h.token == "" {
		h.token = jwtWithClaims(t, map[string]any{
			"resource_access": map[string]any{"realm-management": map[string]any{"roles": h.adminRoles}},
			"scope":           h.scope,
		})
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/token") {
			if h.loginStatus != 0 {
				w.WriteHeader(h.loginStatus)
				_, _ = w.Write([]byte(`{"error":"unauthorized_client"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": h.token, "expires_in": 300})
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/admin/realms/augustin")
		key := path
		if strings.HasPrefix(path, "/group-by-path/") {
			key = "/group-by-path"
		}
		if strings.HasSuffix(path, "/role-mappings") {
			key = "/role-mappings"
		}
		if s := h.status[key]; s != 0 {
			w.WriteHeader(s)
			_, _ = w.Write([]byte(`{"error":"denied"}`))
			return
		}
		switch {
		case path == "/users":
			h.userRequests++
			_, _ = w.Write([]byte(`[]`))
		case path == "/users/count":
			_, _ = w.Write([]byte(`42`))
		case path == "/roles":
			roles := []map[string]string{}
			for _, r := range h.realmRoles {
				roles = append(roles, map[string]string{"name": r})
			}
			_ = json.NewEncoder(w).Encode(roles)
		case strings.HasPrefix(path, "/group-by-path/"):
			p := strings.TrimPrefix(path, "/group-by-path")
			if !h.groups[p] {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"Group path does not exist"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "id" + strings.ReplaceAll(p, "/", "-"), "path": p})
		case strings.HasPrefix(path, "/groups/") && strings.HasSuffix(path, "/role-mappings"):
			id := strings.TrimSuffix(strings.TrimPrefix(path, "/groups/id"), "/role-mappings")
			roles := []map[string]string{}
			for _, r := range h.groupRoles[strings.ReplaceAll(id, "-", "/")] {
				roles = append(roles, map[string]string{"name": r})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"realmMappings": roles})
		case path == "/clients":
			_, _ = w.Write([]byte(orDefault(h.clients, "[]")))
		case path == "":
			_ = json.NewEncoder(w).Encode(map[string]any{"realm": "augustin", "smtpServer": h.smtp})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)
	k := &Keycloak{
		hostname: srv.URL, ClientID: "backend", ClientSecret: "secret", Realm: "augustin",
		Context: context.Background(), VendorGroup: "vendors", CustomerGroup: "customer",
		BackofficeGroup: "backoffice", NewspaperGroup: "newspapers",
	}
	k.Client = gocloak.NewClient(srv.URL)
	return k
}

// healthySetup is a fake Keycloak with everything the backend needs
func healthySetup() *healthKeycloak {
	return &healthKeycloak{
		adminRoles: []string{"manage-users", "view-users", "query-users", "query-groups", "view-realm", "view-clients"},
		groups: map[string]bool{
			"/vendors": true, "/customer": true, "/backoffice": true, "/customer/newspapers": true,
			"/customer/newspapers/digital_edition": true,
		},
		realmRoles: []string{"admin", "backoffice", "vendor", "offline_access"},
		groupRoles: map[string][]string{"/vendors": {"vendor"}},
		smtp:       map[string]string{"host": "mail.example.com", "from": "noreply@example.com"},
		scope:      "profile email kc-admin-api",
	}
}

func checkByID(t *testing.T, r health.Section, id string) health.Check {
	t.Helper()
	for _, c := range r.Checks {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("check %s missing in %+v", id, r.Checks)
	return health.Check{}
}

func TestHealthAllOK(t *testing.T) {
	k := healthySetup().start(t)
	r := k.Health([]string{"digital_edition"}, nil)

	require.Equal(t, health.OK, r.Status, "%+v", r.Checks)
	require.Contains(t, r.Summary, "„augustin“")
	require.Contains(t, r.Summary, "„backend“")
	require.Len(t, r.Checks, 8)
	for _, c := range r.Checks {
		require.Equal(t, health.OK, c.Status, c.ID)
		require.NotEmpty(t, c.Title)
		require.NotEmpty(t, c.Message)
	}
	require.Contains(t, checkByID(t, r, "users").Message, "42 Benutzer")
	require.Contains(t, checkByID(t, r, "smtp").Message, "mail.example.com")
	require.Empty(t, checkByID(t, r, "service-account-roles").Details)
	require.Empty(t, checkByID(t, r, "license-groups").Details)
	require.Equal(t, "Im Token enthalten.", checkByID(t, r, "admin-api-scope").Message)
}

func TestHealthAdminAPIScopeMissing(t *testing.T) {
	cases := []struct {
		name       string
		scope      string
		userStatus int
		status     string
		message    string
	}{
		{"rejected by keycloak", "profile email", http.StatusUnauthorized, health.Error, "lehnt die Admin-API ab"},
		{"older keycloak", "profile email", 0, health.Warning, "Ab Keycloak 26.8.2"},
		{"no scope claim", "", 0, health.Warning, "Ab Keycloak 26.8.2"},
		{"denied for another reason", "profile email", http.StatusForbidden, health.Warning, "Ab Keycloak 26.8.2"},
		{"similar scope name", "kc-admin-api-extra", http.StatusUnauthorized, health.Error, "lehnt die Admin-API ab"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := healthySetup()
			h.scope = tc.scope
			if tc.userStatus != 0 {
				h.status = map[string]int{"/users": tc.userStatus}
			}
			r := h.start(t).Health(nil, nil)
			c := checkByID(t, r, "admin-api-scope")
			require.Equal(t, tc.status, c.Status)
			require.Contains(t, c.Message, tc.message)
			require.NotEqual(t, health.OK, r.Status)
		})
	}
}

func TestHealthWithoutClient(t *testing.T) {
	r := (&Keycloak{Realm: "augustin"}).Health(nil, nil)
	require.Equal(t, health.Error, r.Status)
	require.Len(t, r.Checks, 1)
	require.Contains(t, r.Checks[0].Message, "KEYCLOAK_*")
}

func TestHealthLoginFails(t *testing.T) {
	h := healthySetup()
	h.loginStatus = http.StatusUnauthorized
	r := h.start(t).Health(nil, nil)

	require.Equal(t, health.Error, r.Status)
	require.Len(t, r.Checks, 1, "nothing else is checked without a login")
	require.Contains(t, r.Checks[0].Message, "Anmeldung fehlgeschlagen")
	require.Zero(t, h.userRequests)
}

func TestHealthKeycloakUnreachable(t *testing.T) {
	k := &Keycloak{hostname: "http://127.0.0.1:1", ClientID: "backend", Realm: "augustin", Context: context.Background()}
	k.Client = gocloak.NewClient(k.hostname)
	r := k.Health(nil, nil)

	require.Equal(t, health.Error, r.Status)
	require.Contains(t, r.Checks[0].Message, "Nicht erreichbar")
}

func TestHealthServiceAccountRoles(t *testing.T) {
	cases := []struct {
		name    string
		roles   []string
		status  string
		message string
		details []string
	}{
		{"missing required", []string{"view-users", "view-realm"}, health.Error, "Fehlende Rollen",
			[]string{"manage-users", "query-users", "query-groups"}},
		{"missing optional", []string{"manage-users", "view-users", "query-users", "query-groups"}, health.Warning,
			"Für diese Seite fehlt", []string{"view-realm"}},
		{"excess", []string{"realm-admin", "manage-realm", "manage-users", "view-users", "query-users", "query-groups", "view-realm", "view-clients"},
			health.Warning, "Mehr Rechte", []string{"realm-admin", "manage-realm"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := healthySetup()
			h.adminRoles = tc.roles
			c := checkByID(t, h.start(t).Health(nil, nil), "service-account-roles")
			require.Equal(t, tc.status, c.Status)
			require.Contains(t, c.Message, tc.message)
			joined := strings.Join(c.Details, "\n")
			for _, d := range tc.details {
				require.Contains(t, joined, d)
			}
		})
	}
}

func TestHealthUnreadableToken(t *testing.T) {
	for name, token := range map[string]string{
		"not a jwt":       "opaque",
		"bad base64":      "a.!!!.c",
		"bad json":        "a." + base64.RawURLEncoding.EncodeToString([]byte("[")) + ".c",
		"no client roles": "e30." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"x"}`)) + ".sig",
	} {
		t.Run(name, func(t *testing.T) {
			h := healthySetup()
			h.token = token
			r := h.start(t).Health(nil, nil)
			c := checkByID(t, r, "service-account-roles")
			require.Equal(t, health.Warning, c.Status)
			require.True(t, strings.HasPrefix(c.Message, "Rollen nicht lesbar") || c.Message == "Token enthält keine Client-Rollen.", c.Message)
			scope := checkByID(t, r, "admin-api-scope")
			require.Equal(t, health.Warning, scope.Status)
			require.True(t, strings.HasPrefix(scope.Message, "Scope nicht lesbar") || strings.HasPrefix(scope.Message, "Fehlt."), scope.Message)
		})
	}
}

func TestHealthDeniedRequests(t *testing.T) {
	h := healthySetup()
	h.status = map[string]int{
		"/users":         http.StatusForbidden,
		"/roles":         http.StatusForbidden,
		"/group-by-path": http.StatusForbidden,
		"":               http.StatusForbidden,
	}
	r := h.start(t).Health([]string{"digital_edition"}, nil)

	require.Equal(t, health.Error, r.Status)
	users := checkByID(t, r, "users")
	require.Equal(t, health.Error, users.Status)
	require.Contains(t, users.Message, "„view-users“")
	require.Equal(t, health.Warning, checkByID(t, r, "realm-roles").Status)
	require.Contains(t, checkByID(t, r, "realm-roles").Message, "„view-realm“")
	require.Equal(t, health.Error, checkByID(t, r, "groups").Status)
	require.Contains(t, checkByID(t, r, "groups").Message, "„query-groups“")
	require.Equal(t, health.Error, checkByID(t, r, "license-groups").Status)
	require.Equal(t, health.Warning, checkByID(t, r, "smtp").Status)
}

func TestHealthOtherRequestErrors(t *testing.T) {
	h := healthySetup()
	h.status = map[string]int{"/users": http.StatusUnauthorized, "/users/count": http.StatusInternalServerError}
	r := h.start(t).Health(nil, nil)
	require.Contains(t, checkByID(t, r, "users").Message, "(401)")

	h = healthySetup()
	h.status = map[string]int{"/users/count": http.StatusInternalServerError, "/roles": http.StatusInternalServerError}
	r = h.start(t).Health(nil, nil)
	users := checkByID(t, r, "users")
	require.Equal(t, health.OK, users.Status, "the user count is only extra information")
	require.Equal(t, "Lesbar.", users.Message)
	require.Contains(t, checkByID(t, r, "realm-roles").Message, "500")
}

func TestHealthMissingRealmRoles(t *testing.T) {
	cases := []struct {
		roles   []string
		status  string
		missing []string
	}{
		{[]string{"admin", "vendor"}, health.Warning, []string{"backoffice"}},
		{[]string{"backoffice", "vendor"}, health.Warning, []string{"admin"}},
		{[]string{"admin", "backoffice"}, health.Error, []string{"vendor"}},
		{[]string{"vendor"}, health.Error, []string{"admin", "backoffice"}},
		{nil, health.Error, []string{"admin", "backoffice", "vendor"}},
	}
	for _, tc := range cases {
		h := healthySetup()
		h.realmRoles = tc.roles
		c := checkByID(t, h.start(t).Health(nil, nil), "realm-roles")
		require.Equal(t, tc.status, c.Status, tc.roles)
		require.Equal(t, "Fehlen:", c.Message)
		require.Equal(t, tc.missing, c.Details)
	}
}

func TestHealthVendorGroupRole(t *testing.T) {
	h := healthySetup()
	h.groupRoles = map[string][]string{"/vendors": {"offline_access"}}
	c := checkByID(t, h.start(t).Health(nil, nil), "groups")
	require.Equal(t, health.Error, c.Status)
	require.Equal(t, "„/vendors“ weist die Rolle „vendor“ nicht zu.", c.Message)

	h = healthySetup()
	h.status = map[string]int{"/role-mappings": http.StatusForbidden}
	c = checkByID(t, h.start(t).Health(nil, nil), "groups")
	require.Equal(t, health.Error, c.Status)
	require.Contains(t, c.Message, "„view-users“")
}

func TestHealthMissingGroups(t *testing.T) {
	h := healthySetup()
	delete(h.groups, "/backoffice")
	delete(h.groups, "/customer/newspapers")
	c := checkByID(t, h.start(t).Health(nil, nil), "groups")
	require.Equal(t, health.Error, c.Status)
	require.Equal(t, []string{"/backoffice", "/customer/newspapers"}, c.Details)
}

func TestHealthLicenseGroups(t *testing.T) {
	k := healthySetup().start(t)

	c := checkByID(t, k.Health(nil, nil), "license-groups")
	require.Equal(t, health.OK, c.Status)
	require.Equal(t, "Keine.", c.Message)

	r := k.Health([]string{"digital_edition", "digital_editon"}, nil)
	c = checkByID(t, r, "license-groups")
	require.Equal(t, health.Warning, c.Status)
	require.Equal(t, []string{"/customer/newspapers/digital_editon"}, c.Details)
	require.Equal(t, health.Warning, r.Status)

	c = checkByID(t, k.Health(nil, errors.New("connection refused")), "license-groups")
	require.Equal(t, health.Error, c.Status)
	require.Contains(t, c.Message, "Datenbank")
	require.Contains(t, c.Message, "connection refused")
}

func TestHealthSMTP(t *testing.T) {
	for name, smtp := range map[string]map[string]string{
		"none":      nil,
		"no sender": {"host": "mail.example.com"},
	} {
		t.Run(name, func(t *testing.T) {
			h := healthySetup()
			h.smtp = smtp
			c := checkByID(t, h.start(t).Health(nil, nil), "smtp")
			require.Equal(t, health.Error, c.Status)
			require.Contains(t, c.Message, "Kein SMTP-Server")
		})
	}
}

func TestDescribeAPIError(t *testing.T) {
	require.Contains(t, describeAPIError(&gocloak.APIError{Code: 0, Message: "dial tcp"}, "view-users"), "Nicht erreichbar")
	require.Equal(t, "plain", describeAPIError(errors.New("plain"), "view-users"))
}

var frontendRedirects = []RedirectTarget{
	{Name: "Login Backoffice", URI: "https://shop.example.com/backoffice"},
	{Name: "Mails an Verkäufer*innen", URI: "https://shop.example.com/me"},
	{Name: "Mails an Kund*innen", URI: "https://zeitung.example.com/"},
}

func TestHealthFrontendClient(t *testing.T) {
	cases := []struct {
		name    string
		client  string
		status  string
		message string
		details []string
	}{
		{"ok", `[{"clientId":"frontend","redirectUris":["https://shop.example.com/*","https://zeitung.example.com/*"],"webOrigins":["+"]}]`,
			health.OK, "Redirect-URIs stimmen.", nil},
		{"relative to the root URL", `[{"clientId":"frontend","rootUrl":"https://shop.example.com","redirectUris":["/*","https://zeitung.example.com/"],"webOrigins":["https://shop.example.com"],"attributes":{"post.logout.redirect.uris":"+"}}]`,
			health.OK, "Redirect-URIs stimmen.", nil},
		{"any redirect", `[{"clientId":"frontend","redirectUris":["*"],"webOrigins":["*"]}]`,
			health.Warning, "Erlaubt jede Redirect-URI.", nil},
		{"missing redirects", `[{"clientId":"frontend","redirectUris":["https://shop.example.com/backoffice*"],"webOrigins":["+"]}]`,
			health.Error, "Falsch eingestellt:", []string{
				"Redirect-URI fehlt: https://shop.example.com/me (Mails an Verkäufer*innen)",
				"Redirect-URI fehlt: https://zeitung.example.com/ (Mails an Kund*innen)",
			}},
		{"web origin missing", `[{"clientId":"frontend","redirectUris":["*"],"webOrigins":["https://other.example.com"]}]`,
			health.Error, "Falsch eingestellt:", []string{"Web-Origin fehlt: https://shop.example.com"}},
		{"derived web origin without redirect", `[{"clientId":"frontend","redirectUris":["https://zeitung.example.com/*"],"webOrigins":["+"]}]`,
			health.Error, "Falsch eingestellt:", []string{
				"Redirect-URI fehlt: https://shop.example.com/backoffice (Login Backoffice)",
				"Redirect-URI fehlt: https://shop.example.com/me (Mails an Verkäufer*innen)",
				"Web-Origin fehlt: https://shop.example.com",
			}},
		{"logout redirect missing", `[{"clientId":"frontend","redirectUris":["https://shop.example.com/*","https://zeitung.example.com/*"],"webOrigins":["+"],"attributes":{"post.logout.redirect.uris":"https://zeitung.example.com/*##https://other.example.com"}}]`,
			health.Warning, "Falsch eingestellt:", []string{"Logout-Redirect-URI fehlt: https://shop.example.com/backoffice"}},
		{"client missing", `[]`, health.Error, "Fehlt.", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := healthySetup()
			h.clients = tc.client
			c := checkByID(t, h.start(t).Health(nil, nil, frontendRedirects...), "frontend-client")
			require.Equal(t, tc.status, c.Status)
			require.Equal(t, tc.message, c.Message)
			require.Equal(t, tc.details, c.Details)
		})
	}
}

func TestHealthFrontendClientNotReadable(t *testing.T) {
	h := healthySetup()
	h.status = map[string]int{"/clients": http.StatusForbidden}
	c := checkByID(t, h.start(t).Health(nil, nil, frontendRedirects...), "frontend-client")
	require.Equal(t, health.Warning, c.Status)
	require.Contains(t, c.Message, "„view-clients“")
}

func TestHealthWithoutRedirects(t *testing.T) {
	r := healthySetup().start(t).Health(nil, nil)
	for _, c := range r.Checks {
		require.NotEqual(t, "frontend-client", c.ID)
	}
}

func TestOriginOfInvalidURI(t *testing.T) {
	require.Equal(t, "http://[::1", origin("http://[::1"))
	require.Equal(t, "https://shop.example.com", origin("https://shop.example.com/me?x=1"))
}
