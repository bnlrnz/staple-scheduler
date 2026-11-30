package main

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"staple-scheduler/auth"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
)

func TestLoginRejectsWrongPassword(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	hash, err := bcrypt.GenerateFromPassword([]byte("secret"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE admin (admin_id TEXT PRIMARY KEY, password TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO admin VALUES ('admin', ?)`, string(hash)); err != nil {
		t.Fatal(err)
	}
	auth.Init("01234567890123456789012345678901")
	app := &App{db: db}

	attempt := func(password string) int {
		body := fmt.Sprintf(`{"username":"admin","password":%q}`, password)
		req := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = req
		app.Login(c)
		return w.Code
	}

	if got := attempt("wrong"); got != http.StatusUnauthorized {
		t.Fatalf("wrong password returned %d, want 401", got)
	}
	if got := attempt("secret"); got != http.StatusOK {
		t.Fatalf("correct password returned %d, want 200", got)
	}
}

func TestRootRedirect(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/", rootRedirect)

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))

	if w.Code != http.StatusFound || w.Header().Get("Location") != "/admin" {
		t.Fatalf("got %d %q, want 302 /admin", w.Code, w.Header().Get("Location"))
	}
}

func TestLoginLimit(t *testing.T) {
	app := &App{}
	for i := 0; i < maxLoginAttempts; i++ {
		if !app.allowLogin("1.2.3.4") {
			t.Fatalf("attempt %d unexpectedly limited", i+1)
		}
	}
	if app.allowLogin("1.2.3.4") {
		t.Fatal("expected the next attempt to be limited")
	}
	if !app.allowLogin("5.6.7.8") {
		t.Fatal("another address should not be limited")
	}
	app.loginOK("1.2.3.4")
	if !app.allowLogin("1.2.3.4") {
		t.Fatal("successful login should reset the counter")
	}
}
