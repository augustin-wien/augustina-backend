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
	loginStatus  int               // status of the token endpoint, 0 for a token
	token        string            // access token, defaults to one with adminRoles
	adminRoles   []string          // realm-management roles in the token
	status       map[string]int    // admin API path -> status
	groups       map[string]bool   // existing group paths
	realmRoles   []string          // realm roles
	smtp         map[string]string // SMTP settings of the realm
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
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "id" + p, "path": p})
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
		adminRoles: []string{"manage-users", "view-users", "query-users", "query-groups", "view-realm"},
		groups: map[string]bool{
			"/vendors": true, "/customer": true, "/backoffice": true, "/customer/newspapers": true,
			"/customer/newspapers/digital_edition": true,
		},
		realmRoles: []string{"admin", "backoffice", "offline_access"},
		smtp:       map[string]string{"host": "mail.example.com", "from": "noreply@example.com"},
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
	require.Len(t, r.Checks, 7)
	for _, c := range r.Checks {
		require.Equal(t, health.OK, c.Status, c.ID)
		require.NotEmpty(t, c.Title)
		require.NotEmpty(t, c.Message)
	}
	require.Contains(t, checkByID(t, r, "users").Message, "42 Benutzer")
	require.Contains(t, checkByID(t, r, "smtp").Message, "mail.example.com")
	require.Equal(t, []string{"Rollen: manage-users, view-users, query-users, query-groups, view-realm"}, checkByID(t, r, "service-account-roles").Details)
	require.Equal(t, []string{"/customer/newspapers/digital_edition"}, checkByID(t, r, "license-groups").Details)
}

func TestHealthWithoutClient(t *testing.T) {
	r := (&Keycloak{Realm: "augustin"}).Health(nil, nil)
	require.Equal(t, health.Error, r.Status)
	require.Len(t, r.Checks, 1)
	require.Contains(t, r.Checks[0].Message, "KEYCLOAK_CLIENT_SECRET")
}

func TestHealthLoginFails(t *testing.T) {
	h := healthySetup()
	h.loginStatus = http.StatusUnauthorized
	r := h.start(t).Health(nil, nil)

	require.Equal(t, health.Error, r.Status)
	require.Len(t, r.Checks, 1, "nothing else is checked without a login")
	require.Contains(t, r.Checks[0].Message, "kann sich nicht anmelden")
	require.Zero(t, h.userRequests)
}

func TestHealthKeycloakUnreachable(t *testing.T) {
	k := &Keycloak{hostname: "http://127.0.0.1:1", ClientID: "backend", Realm: "augustin", Context: context.Background()}
	k.Client = gocloak.NewClient(k.hostname)
	r := k.Health(nil, nil)

	require.Equal(t, health.Error, r.Status)
	require.Contains(t, r.Checks[0].Message, "nicht erreichbar")
}

func TestHealthServiceAccountRoles(t *testing.T) {
	cases := []struct {
		name    string
		roles   []string
		status  string
		message string
		details []string
	}{
		{"missing required", []string{"view-users", "view-realm"}, health.Error, "fehlen Rollen",
			[]string{"manage-users", "query-users", "query-groups"}},
		{"missing optional", []string{"manage-users", "view-users", "query-users", "query-groups"}, health.Warning,
			"für diese Prüfung fehlt", []string{"view-realm"}},
		{"excess", []string{"realm-admin", "manage-realm", "manage-users", "view-users", "query-users", "query-groups", "view-realm"},
			health.Warning, "mehr Rechte", []string{"realm-admin", "manage-realm"}},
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
			c := checkByID(t, h.start(t).Health(nil, nil), "service-account-roles")
			require.Equal(t, health.Warning, c.Status)
			require.Contains(t, c.Message, "tatsächlich darf")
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
	require.Equal(t, "Benutzer können gelesen werden.", users.Message)
	require.Contains(t, checkByID(t, r, "realm-roles").Message, "500")
}

func TestHealthMissingRealmRoles(t *testing.T) {
	h := healthySetup()
	h.realmRoles = []string{"admin"}
	c := checkByID(t, h.start(t).Health(nil, nil), "realm-roles")
	require.Equal(t, health.Warning, c.Status)
	require.Contains(t, c.Message, "„backoffice“ fehlt")

	h = healthySetup()
	h.realmRoles = nil
	c = checkByID(t, h.start(t).Health(nil, nil), "realm-roles")
	require.Equal(t, health.Error, c.Status)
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
	require.Contains(t, c.Message, "Keine Ausgabe")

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
			require.Contains(t, c.Message, "kein SMTP-Server")
		})
	}
}

func TestDescribeAPIError(t *testing.T) {
	require.Contains(t, describeAPIError(&gocloak.APIError{Code: 0, Message: "dial tcp"}, "view-users"), "nicht erreichbar")
	require.Equal(t, "plain", describeAPIError(errors.New("plain"), "view-users"))
}
