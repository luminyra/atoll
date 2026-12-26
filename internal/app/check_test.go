package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCheckAsksWardAboutItsKeys has a key that only reads pass, and no other,
// and does not take a ward that is away for a wrong key.
func TestCheckAsksWardAboutItsKeys(t *testing.T) {
	ward := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer rk_shop":
			_, _ = io.WriteString(w, `{"appId":"shop","readOnly":true}`)
		case "Bearer rk_full":
			_, _ = io.WriteString(w, `{"appId":"shop"}`)
		case "Bearer sk_shop":
			t.Error("a full key was sent")
		case "Bearer rk_ill":
			w.WriteHeader(http.StatusBadGateway)
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer ward.Close()
	check := func(at, key string) (string, error) {
		t.Helper()
		file := filepath.Join(t.TempDir(), "atoll.toml")
		text := ""
		if key != "" {
			text = "[ward.secret_keys]\nshop = \"" + key + "\"\n"
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		err := Check(t.Context(), []string{"-config", file}, Options{Log: io.Discard, Lookup: env(map[string]string{
			"ATOLL_DATABASE_URL": "postgres://127.0.0.1:1/atoll", "ATOLL_WARD_ORIGIN": at, "ATOLL_PROVIDER": "opensandbox", "ATOLL_ORIGIN": "http://127.0.0.1:1",
			"ATOLL_PROVIDER_KEY": "k", "ATOLL_BACKEND_ID": "eu", "ATOLL_USERS": "internal", "ATOLL_NETWORK_HOSTS": "11.0.0.7",
		})}, &out)
		return out.String(), err
	}
	const away = "http://127.0.0.1:1"
	for _, tc := range []struct{ at, key, want string }{
		{ward.URL, "rk_shop", ""},
		{away, "", ""}, // without a key ward is not asked.
		{ward.URL, "rk_full", "rk_"},
		{ward.URL, "rk_blog", "does not take"},
		{ward.URL, "sk_shop", "full key"},
		{ward.URL, "shop", "rk_"},
		{ward.URL, "rk_ill", "is not known"},
		{away, "rk_shop", "is not known"},
	} {
		out, err := check(tc.at, tc.key)
		if tc.want == "" {
			if err != nil || out != "configuration ok\n" {
				t.Errorf("%s at %s: %q, %v", tc.key, tc.at, out, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(out, "ok") || tc.key != "shop" && strings.Contains(err.Error(), tc.key) {
			t.Errorf("%s at %s: %q, %v; want %q", tc.key, tc.at, out, err, tc.want)
		}
	}
}
