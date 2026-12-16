package web_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/argon2"

	"github.com/wari-sul/oryn-desk/internal/config"
	"github.com/wari-sul/oryn-desk/internal/knowledge"
	"github.com/wari-sul/oryn-desk/internal/properties"
	"github.com/wari-sul/oryn-desk/internal/store"
	"github.com/wari-sul/oryn-desk/internal/store/storetest"
	"github.com/wari-sul/oryn-desk/internal/web"
	"github.com/wari-sul/oryn-desk/internal/workflow"
)

// Mutation check (manual, compiling): temporarily change the CSRF guard
// condition to `if false {` (or the role check to `if true || ... {`),
// run `go test ./internal/web/ -run 'TestRequireCSRF|TestRequireRole'`,
// and confirm the 403 cases fail. Revert before committing.

func TestPasswordHashVerify(t *testing.T) {
	h, err := web.HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := web.VerifyPassword("correct horse battery staple", h); err != nil || !ok {
		t.Fatalf("verify correct = %v, %v", ok, err)
	}
	if ok, err := web.VerifyPassword("wrong", h); err != nil || ok {
		t.Fatalf("verify wrong = %v, %v", ok, err)
	}
	// Hashes produced by store.HashPassword must verify here.
	sh, err := store.HashPassword("seeded-password")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := web.VerifyPassword("seeded-password", sh); err != nil || !ok {
		t.Fatalf("verify store hash = %v, %v", ok, err)
	}
	if ok, err := web.VerifyPassword("nope", sh); err != nil || ok {
		t.Fatalf("verify store hash wrong = %v, %v", ok, err)
	}
}

func TestPasswordVerifyRawStdEncoding(t *testing.T) {
	salt := []byte{0xfb, 0xff, 0xbe, 0xef, 0x00, 0x01, 0x02, 0x03, 0xfe, 0xdc, 0xba, 0x98, 0x76, 0x54, 0x32, 0x10}
	h := argon2.IDKey([]byte("std-password"), salt, 1, 65536, 4, 32)
	stdSalt := base64.RawStdEncoding.EncodeToString(salt)
	if !strings.ContainsAny(stdSalt, "+/") {
		t.Fatalf("test salt does not exercise std alphabet: %q", stdSalt)
	}
	encoded := fmt.Sprintf("$argon2id$v=19$m=65536,t=1,p=4$%s$%s",
		stdSalt, base64.RawStdEncoding.EncodeToString(h))
	if ok, err := web.VerifyPassword("std-password", encoded); err != nil || !ok {
		t.Fatalf("verify rawstd = %v, %v", ok, err)
	}
	if ok, err := web.VerifyPassword("wrong", encoded); err != nil || ok {
		t.Fatalf("verify rawstd wrong = %v, %v", ok, err)
	}
}

func TestPasswordVerifyRejectsMalformed(t *testing.T) {
	good, err := web.HashPassword("pw123456")
	if err != nil {
		t.Fatal(err)
	}
	bad := []string{
		"",
		"not-a-hash",
		"$argon2i$v=19$m=65536,t=1,p=4$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		strings.Replace(good, "v=19", "v=99", 1),
		strings.Replace(good, "m=65536", "m=999999999", 1),
		strings.Replace(good, "t=1", "t=0", 1),
		strings.Replace(good, "m=65536", "m=abc", 1),
		"$argon2id$v=19$m=65536,t=1,p=4$%%%$%%%",
		"$argon2id$v=19$t=1,p=4$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
	}
	for _, b := range bad {
		if ok, err := web.VerifyPassword("pw123456", b); err == nil || ok {
			t.Errorf("VerifyPassword(%q) = %v, %v, want error", b, ok, err)
		}
	}
}

func authPrincipal(role, csrf string) *web.Principal {
	return &web.Principal{
		UserID:   uuid.MustParse("33333333-3333-4333-8333-333333333333"),
		TenantID: store.SeedTenantA,
		Role:     role, CSRFToken: csrf,
	}
}

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
}

func TestRequireAuth(t *testing.T) {
	h := web.RequireAuth(okHandler())

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "http://example.com/inbox", nil))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("browser unauth = %d loc=%q, want 303 /login", rec.Code, rec.Header().Get("Location"))
	}

	req := httptest.NewRequest("GET", "http://example.com/inbox", nil)
	req.Header.Set("Accept", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("json unauth = %d, want 401", rec.Code)
	}

	req = httptest.NewRequest("GET", "http://example.com/inbox", nil)
	req.Header.Set("HX-Request", "true")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("HX-Redirect") != "/login" {
		t.Fatalf("htmx unauth = %d hx=%q, want 401 /login", rec.Code, rec.Header().Get("HX-Redirect"))
	}

	req = httptest.NewRequest("GET", "http://example.com/inbox", nil)
	req = req.WithContext(web.WithPrincipal(req.Context(), authPrincipal("owner", "csrf")))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("auth = %d, want 200", rec.Code)
	}
}

func TestRequireRole(t *testing.T) {
	h := web.RequireRole("owner", "manager")(okHandler())
	run := func(p *web.Principal) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "http://example.com/settings", nil)
		if p != nil {
			req = req.WithContext(web.WithPrincipal(req.Context(), p))
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := run(authPrincipal("owner", "c")); rec.Code != http.StatusOK {
		t.Fatalf("owner = %d, want 200", rec.Code)
	}
	if rec := run(authPrincipal("manager", "c")); rec.Code != http.StatusOK {
		t.Fatalf("manager = %d, want 200", rec.Code)
	}
	if rec := run(authPrincipal("agent", "c")); rec.Code != http.StatusForbidden {
		t.Fatalf("agent = %d, want 403", rec.Code)
	}
	if rec := run(authPrincipal("", "c")); rec.Code != http.StatusForbidden {
		t.Fatalf("empty role = %d, want 403", rec.Code)
	}
	if rec := run(nil); rec.Code != http.StatusForbidden {
		t.Fatalf("no principal = %d, want 403", rec.Code)
	}
}

func TestRequireCSRF(t *testing.T) {
	const csrf = "csrf-secret-token"
	h := web.RequireCSRF(okHandler())

	makeReq := func(t *testing.T, setup func(*http.Request)) *http.Request {
		t.Helper()
		req := httptest.NewRequest("POST", "http://example.com/inbox", nil)
		req = req.WithContext(web.WithPrincipal(req.Context(), authPrincipal("owner", csrf)))
		if setup != nil {
			setup(req)
		}
		return req
	}
	serve := func(req *http.Request) int {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}

	cases := []struct {
		name  string
		setup func(*http.Request)
		want  int
	}{
		{"missing token", func(r *http.Request) {
			r.Header.Set("Origin", "http://example.com")
		}, http.StatusForbidden},
		{"wrong token", func(r *http.Request) {
			r.Header.Set("Origin", "http://example.com")
			r.Header.Set("X-CSRF-Token", "wrong-token")
		}, http.StatusForbidden},
		{"foreign origin", func(r *http.Request) {
			r.Header.Set("Origin", "https://evil.example.com")
			r.Header.Set("X-CSRF-Token", csrf)
		}, http.StatusForbidden},
		{"sec fetch cross-site", func(r *http.Request) {
			r.Header.Set("Origin", "http://example.com")
			r.Header.Set("Sec-Fetch-Site", "cross-site")
			r.Header.Set("X-CSRF-Token", csrf)
		}, http.StatusForbidden},
		{"missing origin and referer", func(r *http.Request) {
			r.Header.Set("X-CSRF-Token", csrf)
		}, http.StatusForbidden},
		{"valid origin and header token", func(r *http.Request) {
			r.Header.Set("Origin", "http://example.com")
			r.Header.Set("X-CSRF-Token", csrf)
		}, http.StatusOK},
		{"valid referer and header token", func(r *http.Request) {
			r.Header.Set("Referer", "http://example.com/inbox")
			r.Header.Set("X-CSRF-Token", csrf)
		}, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := serve(makeReq(t, tc.setup)); got != tc.want {
				t.Fatalf("code = %d, want %d", got, tc.want)
			}
		})
	}

	for _, field := range []string{"csrf_token", "_csrf"} {
		t.Run("form "+field, func(t *testing.T) {
			body := url.Values{field: {csrf}}.Encode()
			req := httptest.NewRequest("POST", "http://example.com/inbox", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", "http://example.com")
			req = req.WithContext(web.WithPrincipal(req.Context(), authPrincipal("owner", csrf)))
			if got := serve(req); got != http.StatusOK {
				t.Fatalf("form %s = %d, want 200", field, got)
			}
		})
	}

	t.Run("safe method passes without token", func(t *testing.T) {
		req := httptest.NewRequest("GET", "http://example.com/inbox", nil)
		req = req.WithContext(web.WithPrincipal(req.Context(), authPrincipal("owner", csrf)))
		if got := serve(req); got != http.StatusOK {
			t.Fatalf("GET = %d, want 200", got)
		}
	})
}

type authEnv struct {
	ctx   context.Context
	pool  *pgxpool.Pool
	owner *pgx.Conn
	auth  *web.DBAuthService
}

func setupAuthEnv(t *testing.T, owner storetest.Owner) authEnv {
	t.Helper()
	ctx := context.Background()
	d := storetest.NewDB(t, owner)
	ownerConn, err := pgx.Connect(ctx, d.OwnerURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ownerConn.Close(ctx) })
	pool, err := store.NewPool(ctx, d.OwnerURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := store.Seed(ctx, ownerConn, store.SeedOptions{
		OwnerEmail: "owner@demo.oryn.local", OwnerPassword: "demo-password", OwnerName: "Demo Owner",
		ManagerEmail: "manager@demo.oryn.local", ManagerPassword: "manager-password",
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	return authEnv{ctx: ctx, pool: pool, owner: ownerConn, auth: web.NewDBAuthService(pool, time.Hour)}
}

func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func expireSession(t *testing.T, e authEnv, tenantID uuid.UUID, rawToken string) {
	t.Helper()
	err := store.WithTenantTx(e.ctx, e.pool, tenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(e.ctx, `UPDATE sessions SET expires_at = now() - interval '1 minute' WHERE token_hash = $1`, hashToken(rawToken))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDBAuthLoginSessionsAndMemberships(t *testing.T) {
	for _, o := range storetest.Owners() {
		t.Run(string(o), func(t *testing.T) {
			e := setupAuthEnv(t, o)

			p, token, err := e.auth.Login(e.ctx, "OWNER@demo.oryn.local", "demo-password")
			if err != nil {
				t.Fatalf("login: %v", err)
			}
			if p == nil || token == "" || p.CSRFToken == "" {
				t.Fatalf("login principal/token/csrf empty: %+v token=%q", p, token)
			}
			if p.TenantID != store.SeedTenantA || p.TenantSlug != "harborlight-stays" || p.Role != "owner" || !p.IsPlatformAdmin {
				t.Fatalf("principal = %+v, want tenant A owner platform admin", p)
			}
			got, err := e.auth.PrincipalForToken(e.ctx, token)
			if err != nil || got == nil || got.UserID != p.UserID || got.CSRFToken != p.CSRFToken {
				t.Fatalf("PrincipalForToken = %+v, %v", got, err)
			}

			if _, _, err := e.auth.Login(e.ctx, "owner@demo.oryn.local", "wrong-password"); !errors.Is(err, web.ErrInvalidCredentials) {
				t.Fatalf("wrong password err = %v, want ErrInvalidCredentials", err)
			}
			if _, _, err := e.auth.Login(e.ctx, "nobody@demo.oryn.local", "demo-password"); !errors.Is(err, web.ErrInvalidCredentials) {
				t.Fatalf("unknown email err = %v, want ErrInvalidCredentials", err)
			}

			memberships, err := e.auth.ListMemberships(e.ctx, p.UserID)
			if err != nil {
				t.Fatal(err)
			}
			if len(memberships) != 2 || memberships[0].TenantSlug != "harborlight-stays" || memberships[1].TenantSlug != "alpine-ridge" {
				t.Fatalf("memberships = %+v, want harborlight-stays then alpine-ridge", memberships)
			}

			membersA, err := e.auth.ListTenantMembers(e.ctx, store.SeedTenantA)
			if err != nil {
				t.Fatal(err)
			}
			if len(membersA) != 3 {
				t.Fatalf("tenant A members = %d, want 3 (%+v)", len(membersA), membersA)
			}
			membersB, err := e.auth.ListTenantMembers(e.ctx, store.SeedTenantB)
			if err != nil {
				t.Fatal(err)
			}
			if len(membersB) != 1 || membersB[0].Email != "owner@demo.oryn.local" {
				t.Fatalf("tenant B members = %+v, want only owner", membersB)
			}

			// Expired session is rejected.
			mp, mtoken, err := e.auth.Login(e.ctx, "manager@demo.oryn.local", "manager-password")
			if err != nil {
				t.Fatalf("manager login: %v", err)
			}
			expireSession(t, e, mp.TenantID, mtoken)
			if _, err := e.auth.PrincipalForToken(e.ctx, mtoken); !errors.Is(err, web.ErrInvalidSession) {
				t.Fatalf("expired PrincipalForToken err = %v, want ErrInvalidSession", err)
			}

			// Logout invalidates the session (and is idempotent).
			_, token2, err := e.auth.Login(e.ctx, "manager@demo.oryn.local", "manager-password")
			if err != nil {
				t.Fatal(err)
			}
			if err := e.auth.Logout(e.ctx, token2); err != nil {
				t.Fatalf("logout: %v", err)
			}
			if _, err := e.auth.PrincipalForToken(e.ctx, token2); !errors.Is(err, web.ErrInvalidSession) {
				t.Fatalf("after logout err = %v, want ErrInvalidSession", err)
			}
			if err := e.auth.Logout(e.ctx, token2); err != nil {
				t.Fatalf("second logout = %v, want nil", err)
			}
		})
	}
}

func TestDBAuthSwitchTenantAndRLS(t *testing.T) {
	for _, o := range storetest.Owners() {
		t.Run(string(o), func(t *testing.T) {
			e := setupAuthEnv(t, o)

			ownerP, ownerToken, err := e.auth.Login(e.ctx, "owner@demo.oryn.local", "demo-password")
			if err != nil {
				t.Fatal(err)
			}
			if ownerP.TenantID != store.SeedTenantA {
				t.Fatalf("owner login tenant = %s, want A", ownerP.TenantID)
			}
			switched, newToken, err := e.auth.SwitchTenant(e.ctx, ownerToken, store.SeedTenantB)
			if err != nil {
				t.Fatalf("switch: %v", err)
			}
			if switched.TenantID != store.SeedTenantB || switched.TenantSlug != "alpine-ridge" || switched.Role != "owner" {
				t.Fatalf("switched = %+v, want tenant B owner", switched)
			}
			if newToken == ownerToken || switched.CSRFToken == ownerP.CSRFToken || switched.CSRFToken == "" {
				t.Fatal("switch did not rotate session and CSRF tokens")
			}
			if _, err := e.auth.PrincipalForToken(e.ctx, ownerToken); !errors.Is(err, web.ErrInvalidSession) {
				t.Fatalf("old token after switch err = %v, want ErrInvalidSession", err)
			}
			if got, err := e.auth.PrincipalForToken(e.ctx, newToken); err != nil || got.TenantID != store.SeedTenantB {
				t.Fatalf("new token principal = %+v, %v", got, err)
			}

			// Tenant A rows are invisible in tenant B scope and vice versa.
			countProps := func(tenantID uuid.UUID) int {
				var n int
				err := store.WithTenantTx(e.ctx, e.pool, tenantID, func(tx pgx.Tx) error {
					return tx.QueryRow(e.ctx, `SELECT count(*) FROM properties`).Scan(&n)
				})
				if err != nil {
					t.Fatal(err)
				}
				return n
			}
			if n := countProps(store.SeedTenantA); n != 2 {
				t.Fatalf("tenant A properties = %d, want 2 (seeded)", n)
			}
			if n := countProps(store.SeedTenantB); n != 1 {
				t.Fatalf("tenant B properties = %d, want 1 (seeded)", n)
			}
			var foreign int
			err = store.WithTenantTx(e.ctx, e.pool, store.SeedTenantA, func(tx pgx.Tx) error {
				return tx.QueryRow(e.ctx, `SELECT count(*) FROM properties WHERE tenant_id = $1`, store.SeedTenantB).Scan(&foreign)
			})
			if err != nil {
				t.Fatal(err)
			}
			if foreign != 0 {
				t.Fatalf("tenant A session sees %d tenant B properties, want 0", foreign)
			}

			// Manager is only in tenant A: switching to B is refused and session survives.
			mgrP, mgrToken, err := e.auth.Login(e.ctx, "manager@demo.oryn.local", "manager-password")
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := e.auth.SwitchTenant(e.ctx, mgrToken, store.SeedTenantB); !errors.Is(err, web.ErrTenantForbidden) {
				t.Fatalf("manager switch err = %v, want ErrTenantForbidden", err)
			}
			if got, err := e.auth.PrincipalForToken(e.ctx, mgrToken); err != nil || got.TenantID != mgrP.TenantID {
				t.Fatalf("manager session after refused switch = %+v, %v", got, err)
			}
			if _, _, err := e.auth.SwitchTenant(e.ctx, "not-a-token", store.SeedTenantB); !errors.Is(err, web.ErrInvalidSession) {
				t.Fatalf("switch bad token err = %v, want ErrInvalidSession", err)
			}
		})
	}
}

func TestHandleSwitchTenantHandler(t *testing.T) {
	e := setupAuthEnv(t, storetest.SuperuserOwner)
	srv, err := web.NewServer(web.Deps{
		Config: config.Config{MockPMSEnabled: true},
		Pool:   e.pool,
		Auth:   e.auth,
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := web.RequireCSRF(http.HandlerFunc(srv.HandleSwitchTenant))

	p, token, err := e.auth.Login(e.ctx, "owner@demo.oryn.local", "demo-password")
	if err != nil {
		t.Fatal(err)
	}
	body := url.Values{"tenant_id": {store.SeedTenantB.String()}}.Encode()
	req := httptest.NewRequest("POST", "http://example.com/switch-tenant", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://example.com")
	req.Header.Set("X-CSRF-Token", p.CSRFToken)
	req.AddCookie(&http.Cookie{Name: "oryn_desk_session", Value: token})
	req = req.WithContext(web.WithPrincipal(req.Context(), p))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/inbox" {
		t.Fatalf("switch handler = %d loc=%q, want 303 /inbox", rec.Code, rec.Header().Get("Location"))
	}
	var newCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "oryn_desk_session" {
			newCookie = c
		}
	}
	if newCookie == nil || newCookie.Value == "" || newCookie.Value == token || !newCookie.HttpOnly {
		t.Fatalf("switch cookie = %+v, want rotated HttpOnly cookie", newCookie)
	}
	if got, err := e.auth.PrincipalForToken(e.ctx, newCookie.Value); err != nil || got.TenantID != store.SeedTenantB {
		t.Fatalf("new cookie principal = %+v, %v, want tenant B", got, err)
	}

	// HTMX forbidden switch (manager is not a member of tenant B).
	p2, token2, err := e.auth.Login(e.ctx, "manager@demo.oryn.local", "manager-password")
	if err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest("POST", "http://example.com/switch-tenant", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://example.com")
	req.Header.Set("X-CSRF-Token", p2.CSRFToken)
	req.Header.Set("HX-Request", "true")
	req.AddCookie(&http.Cookie{Name: "oryn_desk_session", Value: token2})
	req = req.WithContext(web.WithPrincipal(req.Context(), p2))
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("manager HTMX switch = %d, want 403 (not a member of B)", rec.Code)
	}

	// HTMX success: HX-Redirect to /inbox.
	p3, token3, err := e.auth.Login(e.ctx, "owner@demo.oryn.local", "demo-password")
	if err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest("POST", "http://example.com/switch-tenant", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://example.com")
	req.Header.Set("X-CSRF-Token", p3.CSRFToken)
	req.Header.Set("HX-Request", "true")
	req.AddCookie(&http.Cookie{Name: "oryn_desk_session", Value: token3})
	req = req.WithContext(web.WithPrincipal(req.Context(), p3))
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Header().Get("HX-Redirect") != "/inbox" {
		t.Fatalf("HTMX switch = %d hx-redirect=%q, want /inbox", rec.Code, rec.Header().Get("HX-Redirect"))
	}
}

// Seeded tenant A property 1 carries wifi Harborlight-4B / surf-wave-94 /
// door 4829# and form knowledge with trash + early_checkin keys the
// template does not submit.
func TestPropertyDetailRedactionAccessAndKnowledge(t *testing.T) {
	e := setupAuthEnv(t, storetest.SuperuserOwner)
	mockSyncSvc := &mockSync{}
	knowledgeSvc := knowledge.NewService(e.pool)
	propsSvc := properties.NewService(e.pool)
	srv, err := web.NewServer(web.Deps{
		Config:    config.Config{MockPMSEnabled: true},
		Pool:      e.pool,
		Auth:      e.auth,
		Props:     propsSvc,
		Knowledge: knowledgeSvc,
		Sections:  knowledgeSvc,
		Sync:      mockSyncSvc,
		Audit:     workflow.NewAuditService(e.pool),
	})
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	propPath := "/properties/" + store.SeedPropertyID.String()

	login := func(email, password string) (*web.Principal, string) {
		t.Helper()
		p, token, err := e.auth.Login(e.ctx, email, password)
		if err != nil {
			t.Fatalf("login %s: %v", email, err)
		}
		return p, token
	}
	get := func(p *web.Principal, token, path string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("GET", "http://example.com"+path, nil)
		req.AddCookie(&http.Cookie{Name: "oryn_desk_session", Value: token})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	post := func(p *web.Principal, token, path string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("POST", "http://example.com"+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "http://example.com")
		req.Header.Set("X-CSRF-Token", p.CSRFToken)
		req.AddCookie(&http.Cookie{Name: "oryn_desk_session", Value: token})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	ownerP, ownerTok := login("owner@demo.oryn.local", "demo-password")
	agentP, agentTok := login("agent@demo.oryn.local", "manager-password")
	if agentP.Role != "agent" {
		t.Fatalf("agent principal role=%q, want agent", agentP.Role)
	}

	// Owner sees door code, Wi-Fi name, and instructions on the Access tab,
	// but the Wi-Fi password is never echoed into GET HTML.
	rec := get(ownerP, ownerTok, propPath+"/access")
	if rec.Code != http.StatusOK {
		t.Fatalf("owner access = %d body=%s", rec.Code, rec.Body.String()[:min(300, len(rec.Body.String()))])
	}
	body := rec.Body.String()
	for _, want := range []string{"4829#", "Harborlight-4B", "Schlage keypad"} {
		if !strings.Contains(body, want) {
			t.Fatalf("owner access missing %q", want)
		}
	}
	if strings.Contains(body, "surf-wave-94") {
		t.Fatalf("owner access echoes the Wi-Fi password")
	}

	// Agent sees none of the credential fields on any tab.
	for _, suffix := range []string{"", "/access", "/replies", "/simulate", "/details"} {
		rec = get(agentP, agentTok, propPath+suffix)
		if rec.Code != http.StatusOK {
			t.Fatalf("agent %s = %d", suffix, rec.Code)
		}
		body = rec.Body.String()
		for _, secret := range []string{"4829#", "Harborlight-4B", "surf-wave-94", "Schlage keypad"} {
			if strings.Contains(body, secret) {
				t.Fatalf("agent %s leaks %q", suffix, secret)
			}
		}
	}

	// Access update with a blank Wi-Fi password preserves the stored
	// password and writes a value-free audit entry.
	form := url.Values{
		"wifi_name": {"NewWifi"}, "wifi_password": {""}, "door_code": {"1111"},
		"access_instructions": {"New instructions"}, "pre_checkin_window_hours": {"12"},
		"check_in_time": {"16:00"}, "check_out_time": {"10:00"},
	}
	rec = post(ownerP, ownerTok, propPath+"/access", form)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("access update = %d body=%s", rec.Code, rec.Body.String())
	}
	var wifiName, wifiPassword string
	err = store.WithTenantTx(e.ctx, e.pool, store.SeedTenantA, func(tx pgx.Tx) error {
		return tx.QueryRow(e.ctx, `SELECT wifi_name, wifi_password FROM properties WHERE id = $1`, store.SeedPropertyID).Scan(&wifiName, &wifiPassword)
	})
	if err != nil {
		t.Fatal(err)
	}
	if wifiName != "NewWifi" || wifiPassword != "surf-wave-94" {
		t.Fatalf("property after access update = wifi=%q pass=%q, want NewWifi preserved-pass", wifiName, wifiPassword)
	}
	auditSvc := workflow.NewAuditService(e.pool)
	entries, err := auditSvc.ListAudit(e.ctx, store.SeedTenantA, 50)
	if err != nil {
		t.Fatal(err)
	}
	var auditMeta string
	for _, en := range entries {
		if en.Action == "property.access.update" && en.Target == store.SeedPropertyID.String() {
			auditMeta = string(en.Metadata)
		}
	}
	if auditMeta == "" {
		t.Fatalf("no property.access.update audit entry in %d entries", len(entries))
	}
	if strings.Contains(auditMeta, "surf-wave-94") || strings.Contains(auditMeta, "1111") || strings.Contains(auditMeta, "NewWifi") {
		t.Fatalf("audit metadata contains secret values: %s", auditMeta)
	}

	// Validation rejects bad times and oversized windows.
	for name, bad := range map[string]url.Values{
		"bad check-in":   {"check_in_time": {"25:00"}},
		"bad check-out":  {"check_out_time": {"10:60"}},
		"window too big": {"pre_checkin_window_hours": {"721"}},
	} {
		rec = post(ownerP, ownerTok, propPath+"/access", bad)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s = %d, want 400", name, rec.Code)
		}
	}

	// Import triggers a real sync for the linked integration and does
	// not overwrite pms_import knowledge with a placeholder.
	rec = post(ownerP, ownerTok, propPath+"/knowledge/import", url.Values{})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("knowledge import = %d body=%s", rec.Code, rec.Body.String())
	}
	if mockSyncSvc.calls != 1 {
		t.Fatalf("sync calls=%d, want 1", mockSyncSvc.calls)
	}
	var importFields string
	err = store.WithTenantTx(e.ctx, e.pool, store.SeedTenantA, func(tx pgx.Tx) error {
		return tx.QueryRow(e.ctx, `SELECT fields::text FROM property_knowledge WHERE property_id = $1 AND source = 'pms_import'`, store.SeedPropertyID).Scan(&importFields)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(importFields, "Sunny Loft at 120 Harbor Walk") || strings.Contains(importFields, `"source": "pms_import"`) || strings.Contains(importFields, `"source":"pms_import"`) {
		t.Fatalf("pms_import knowledge corrupted: %s", importFields)
	}

	// Host-only topic created, edited without visibility, and reordered via HTTP
	// stays host-only and never enters AssembleContext for guest prompts.
	rec = post(ownerP, ownerTok, propPath+"/sections", url.Values{
		"title": {"Owner safe"}, "body": {"Spare key inside storage locker 9B."},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("section create = %d body=%s", rec.Code, rec.Body.String())
	}
	secs, err := knowledgeSvc.ListSections(e.ctx, store.SeedTenantA, store.SeedPropertyID)
	if err != nil || len(secs) != 1 {
		t.Fatalf("ListSections = %v len=%d", err, len(secs))
	}
	if secs[0].Visibility != knowledge.VisibilityHost {
		t.Fatalf("created topic visibility = %q, want host", secs[0].Visibility)
	}
	rec = post(ownerP, ownerTok, propPath+"/sections/"+secs[0].ID.String(), url.Values{
		"title": {"Owner safe edited"}, "body": {"Locker 9B code is staff-only."},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("section update = %d body=%s", rec.Code, rec.Body.String())
	}
	pc, err := knowledgeSvc.AssembleContext(e.ctx, store.SeedTenantA, store.SeedPropertyID, &store.SeedReservationID, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range pc.Knowledge.Items {
		if strings.Contains(item.Title, "Owner safe") || strings.Contains(item.FreeText, "Locker 9B") {
			t.Fatalf("host-only topic leaked into AssembleContext: %+v", item)
		}
	}

	// Replies form persists hold_topics to Postgres and clears them when unchecked.
	rec = post(ownerP, ownerTok, propPath+"/reply", url.Values{
		"ai_replies_enabled": {"true"}, "autopilot_enabled": {"true"},
		"hold_topics": {"early_late", "cancellation"},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("reply save = %d body=%s", rec.Code, rec.Body.String())
	}
	storedProp, err := propsSvc.GetProperty(e.ctx, store.SeedTenantA, store.SeedPropertyID)
	if err != nil {
		t.Fatal(err)
	}
	if len(storedProp.HoldTopics) != 2 || storedProp.HoldTopics[0] != "early_late" || storedProp.HoldTopics[1] != "cancellation" {
		t.Fatalf("stored HoldTopics = %v, want [early_late cancellation]", storedProp.HoldTopics)
	}
	rec = get(ownerP, ownerTok, propPath+"/replies")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `value="early_late" checked`) {
		t.Fatalf("replies GET missing checked early_late")
	}
	rec = post(ownerP, ownerTok, propPath+"/reply", url.Values{
		"ai_replies_enabled": {"true"}, "autopilot_enabled": {"false"},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("reply clear = %d body=%s", rec.Code, rec.Body.String())
	}
	storedProp, err = propsSvc.GetProperty(e.ctx, store.SeedTenantA, store.SeedPropertyID)
	if err != nil {
		t.Fatal(err)
	}
	if len(storedProp.HoldTopics) != 0 {
		t.Fatalf("cleared HoldTopics = %v, want empty", storedProp.HoldTopics)
	}
}
