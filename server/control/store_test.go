package control

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"
)

func TestSealedCredentialsCannotMoveBetweenRecords(t *testing.T) {
	store, err := NewStore(&sql.DB{}, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	secret := []byte("not for logs")
	record := Record{Kind: "site", ID: "site-a", Secret: secret}
	record.Secret = store.seal(record)
	if bytes.Contains(record.Secret, secret) {
		t.Fatal("plaintext credential stored")
	}
	got, err := store.OpenSecret(record)
	if err != nil || !bytes.Equal(got, secret) {
		t.Fatalf("credential roundtrip failed: %v", err)
	}
	body, err := json.Marshal(record)
	if err != nil || strings.Contains(string(body), "secret") {
		t.Fatal("record serialization included the secret")
	}
	record.ID = "site-b"
	if _, err := store.OpenSecret(record); err == nil {
		t.Fatal("credential should not decrypt for another record")
	}
}

// The DSN must refer to an empty, disposable database.
func TestPostgresStoreAndAuth(t *testing.T) {
	dsn := os.Getenv("MANAGER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set MANAGER_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	store, err := NewStore(db, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(store.Migrate(ctx))
	check(store.Migrate(ctx))
	auth := NewAuth(store, true)
	check(auth.Bootstrap(ctx, "admin", "testing-password"))
	check(auth.Bootstrap(ctx, "", ""))

	record, err := store.Insert(ctx, Record{Kind: "site", Scope: "scope", Key: "site", Secret: []byte("credential")})
	check(err)
	if _, err := store.Insert(ctx, Record{Kind: record.Kind, Scope: record.Scope, Key: record.Key}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate key error: %v", err)
	}
	i, err := store.GetByKey(ctx, record.Kind, record.Scope, record.Key)
	check(err)
	if i.ID != record.ID {
		t.Fatal("key lookup selected another record")
	}
	check(store.WithLock(ctx, "test", func() error {
		record.Secret = nil
		record.Data = json.RawMessage(`{"checked":true}`)
		updated, err := store.Update(ctx, record)
		if err != nil {
			return err
		}
		decrypted, err := store.OpenSecret(updated)
		if err != nil {
			return err
		}
		if string(decrypted) != "credential" || updated.Version != record.Version+1 {
			t.Fatal("update did not retain the original credential and bump version")
		}
		if _, err := store.Update(ctx, record); !errors.Is(err, ErrConflict) {
			t.Fatalf("stale update error: %v", err)
		}
		if err := store.Delete(ctx, record.Kind, record.ID, record.Version); !errors.Is(err, ErrConflict) {
			t.Fatalf("stale delete error: %v", err)
		}
		return store.Delete(ctx, updated.Kind, updated.ID, updated.Version)
	}))

	mux := http.NewServeMux()
	auth.Register(mux)
	request := func(method, path, body string, cookies []*http.Cookie, csrf string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		if csrf != "" {
			r.Header.Set("X-CSRF-Token", csrf)
		}
		for _, cookie := range cookies {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	login := request("POST", "/api/v1/auth/login", `{"username":"admin","password":"testing-password"}`, nil, "")
	if login.Code != 200 {
		t.Fatalf("admin login failed: %d %s", login.Code, login.Body.String())
	}
	cookies := login.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || !cookies[0].Secure || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatal("session cookie is missing protection")
	}
	var identity sessionIdentity
	check(json.Unmarshal(login.Body.Bytes(), &identity))
	if identity.Username != "admin" || identity.CSRFToken == "" {
		t.Fatal("login did not return the expected session")
	}
	if w := request("GET", "/api/v1/auth/session", "", cookies, ""); w.Code != 200 {
		t.Fatalf("session failed: %d", w.Code)
	}
	if w := request("POST", "/api/v1/auth/logout", "", cookies, ""); w.Code != 403 {
		t.Fatalf("logout lacked CSRF validation: %d", w.Code)
	}
	if w := request("POST", "/api/v1/auth/logout", "", cookies, identity.CSRFToken); w.Code != 204 {
		t.Fatalf("logout failed: %d", w.Code)
	}
	if w := request("GET", "/api/v1/auth/session", "", cookies, ""); w.Code != 401 {
		t.Fatalf("revoked session remained valid: %d", w.Code)
	}
}
