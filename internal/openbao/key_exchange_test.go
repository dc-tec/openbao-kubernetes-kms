package openbao

import (
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestClientTLSKeyExchangePolicy(t *testing.T) {
	for _, tc := range []struct {
		name     string
		policy   TLSKeyExchangePolicy
		version  uint16
		group    tls.CurveID
		accepted bool
	}{
		{"default TLS 1.2", TLSKeyExchangeDefault, tls.VersionTLS12, tls.X25519, true},
		{"default classical TLS 1.3", TLSKeyExchangeDefault, tls.VersionTLS13, tls.X25519, true},
		{"strict TLS 1.2", TLSKeyExchangeRequireHybrid, tls.VersionTLS12, tls.X25519, false},
		{"strict classical TLS 1.3", TLSKeyExchangeRequireHybrid, tls.VersionTLS13, tls.X25519, false},
		{"strict hybrid TLS 1.3", TLSKeyExchangeRequireHybrid, tls.VersionTLS13, tls.X25519MLKEM768, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.TLS.Version != tc.version || r.TLS.CurveID != tc.group {
					t.Errorf("unexpected negotiation: %s %s", tls.VersionName(r.TLS.Version), r.TLS.CurveID)
				}
				_, _ = w.Write([]byte(`{"auth":{"client_token":"fixture"},"data":{"disable_upsert":true}}`))
			}))
			server.TLS = &tls.Config{MinVersion: tc.version, MaxVersion: tc.version, CurvePreferences: []tls.CurveID{tc.group}}
			server.StartTLS()
			t.Cleanup(server.Close)
			ca := writeServerCAFile(t, server)
			client, err := NewClient(ClientConfig{
				Address: server.URL, CACertFile: ca, TLSServerName: "example.com",
				TLSKeyExchangePolicy: tc.policy, Timeout: time.Second, TokenSource: StaticTokenSource{TokenValue: testToken},
			})
			if err != nil {
				t.Fatal(err)
			}
			authClient, err := NewAuthClient(AuthClientConfig{
				Address: server.URL, CACertFile: ca, TLSServerName: "example.com",
				TLSKeyExchangePolicy: tc.policy, Timeout: time.Second,
			})
			if err != nil {
				t.Fatal(err)
			}
			_, transitErr := client.ReadDisableUpsert(t.Context(), "transit")
			_, jwtErr := authClient.LoginJWT(t.Context(), JWTLoginRequest{MountPath: "jwt", Role: "test", JWT: "fixture"})
			_, certErr := authClient.LoginCert(t.Context(), CertLoginRequest{MountPath: "cert"})
			_, renewErr := authClient.RenewSelfToken(t.Context(), testToken, time.Minute)
			for _, err := range []error{transitErr, jwtErr, certErr, renewErr} {
				if tc.accepted && err != nil {
					t.Fatal(err)
				}
				if !tc.accepted && !errors.Is(err, &Error{Class: ErrorClassTLSFailed}) {
					t.Fatalf("expected tls_failed, got %v", err)
				}
			}
			want := int32(0)
			if tc.accepted {
				want = 4
			}
			if got := requests.Load(); got != want {
				t.Errorf("server handled %d requests, want %d", got, want)
			}
		})
	}
}
