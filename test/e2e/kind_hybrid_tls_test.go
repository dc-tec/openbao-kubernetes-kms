//go:build e2e

package e2e

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/dc-tec/openbao-kubernetes-kms/internal/cli"
	"github.com/dc-tec/openbao-kubernetes-kms/internal/openbao"
	"github.com/dc-tec/openbao-kubernetes-kms/test/e2e/framework"
)

func TestKindHybridTLSE2E(t *testing.T) {
	for _, row := range readVersionsPolicy(t).Validation.OpenBao.PreviewMatrix {
		t.Run(row.Version, func(t *testing.T) {
			t.Logf("OpenBao image: %s", row.Image)
			cfg := framework.OpenBaoEnvironmentConfig{Image: row.Image, TLSKeyExchangeGroup: tls.X25519MLKEM768}
			check := func(t *testing.T, ctx context.Context, bao *framework.OpenBaoEnvironment) {
				// OpenBao 2.6.3 predates tls_key_exchange_preferences.
				checkHybridTLSListener(t, ctx, bao, row.Version == "2.6.3")
			}
			runKindKMSV2Smoke(t, cfg, kindSmokeChecks{listener: check})
		})
	}
}

func checkHybridTLSListener(
	t *testing.T, ctx context.Context, bao *framework.OpenBaoEnvironment, acceptsClassical bool,
) {
	t.Helper()
	address, err := url.Parse(bao.Address)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := openbao.NewTLSConfig(bao.CACertFile, bao.TLSServerName, openbao.TLSKeyExchangeDefault)
	if err != nil {
		t.Fatal(err)
	}
	state, err := probeTLSHandshake(ctx, address.Host, cfg)
	if err != nil {
		t.Fatalf("provider TLS defaults: %v", err)
	}
	t.Logf("OpenBao listener probe using provider defaults: %s, %s, %s",
		tls.VersionName(state.Version), state.CurveID, tls.CipherSuiteName(state.CipherSuite))
	if state.Version != tls.VersionTLS13 || state.CurveID != tls.X25519MLKEM768 {
		t.Fatal("expected TLS 1.3 with X25519MLKEM768")
	}

	classical := cfg.Clone()
	classical.MinVersion = tls.VersionTLS13
	classical.CurvePreferences = []tls.CurveID{tls.X25519, tls.CurveP256, tls.CurveP384, tls.CurveP521}
	state, err = probeTLSHandshake(ctx, address.Host, classical)
	if acceptsClassical {
		if err != nil {
			t.Fatalf("classical TLS 1.3 compatibility: %v", err)
		}
		t.Logf("classical-only TLS 1.3 probe negotiated %s", state.CurveID)
	} else {
		requireTLSAlert(t, err, "tls: handshake failure")
	}

	legacy := cfg.Clone()
	legacy.MaxVersion = tls.VersionTLS12
	_, err = probeTLSHandshake(ctx, address.Host, legacy)
	requireTLSAlert(t, err, "tls: protocol version not supported")
}

func probeTLSHandshake(ctx context.Context, host string, cfg *tls.Config) (tls.ConnectionState, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var dialer net.Dialer
	raw, err := dialer.DialContext(ctx, "tcp", host)
	if err != nil {
		return tls.ConnectionState{}, err
	}
	defer func() { _ = raw.Close() }()
	conn := tls.Client(raw, cfg)
	if err := conn.HandshakeContext(ctx); err != nil {
		return tls.ConnectionState{}, err
	}
	return conn.ConnectionState(), nil
}

func requireTLSAlert(t *testing.T, err error, want string) {
	t.Helper()
	var op *net.OpError
	if !errors.As(err, &op) || op.Op != "remote error" || op.Err.Error() != want {
		t.Fatalf("expected remote %q, got %v", want, err)
	}
	t.Logf("OpenBao listener rejected probe: %v", err)
}

func TestKindRequireHybridTLSE2E(t *testing.T) {
	for _, row := range readVersionsPolicy(t).Validation.OpenBao.PreviewMatrix {
		t.Run(row.Version, func(t *testing.T) {
			cfg := framework.OpenBaoEnvironmentConfig{Image: row.Image, TLSKeyExchangeGroup: tls.X25519MLKEM768}
			checks := kindSmokeChecks{
				policy: openbao.TLSKeyExchangeRequireHybrid,
				beforeColdRead: func(t *testing.T, ctx context.Context, docker, node string, bao *framework.OpenBaoEnvironment) {
					checkKindDoctorHandshake(t, ctx, docker, node, true)
					if row.Version != "2.6.3" {
						if err := bao.RestartTLSListener(ctx, tls.X25519); err != nil {
							t.Fatal(err)
						}
						checkKindDoctorHandshake(t, ctx, docker, node, false)
						runKindKMSClient(t, ctx, docker, node, kmsClientModeExpectOutage)
						if err := bao.RestartTLSListener(ctx, tls.X25519MLKEM768); err != nil {
							t.Fatal(err)
						}
						checkKindDoctorHandshake(t, ctx, docker, node, true)
						runKindKMSClient(t, ctx, docker, node, kmsClientModeReadSample)
					}
				},
			}
			runKindKMSV2Smoke(t, cfg, checks)
		})
	}
}

func checkKindDoctorHandshake(t *testing.T, ctx context.Context, docker, node string, hybrid bool) {
	t.Helper()
	id := kindProviderContainerID(t, ctx, docker, node)
	// Keep the JSON report separate from the expected stderr diagnostics on rejection.
	// #nosec G204 G702 -- the Kind node, provider container ID, and command come from this fixture.
	cmd := exec.CommandContext(ctx, docker, "exec", node, "crictl", "exec", id,
		"/bao-kms-provider", "doctor", "--config", kindProviderConfigPath, "--output=json")
	output, err := cmd.Output()
	if (err == nil) != hybrid {
		t.Fatalf("unexpected doctor exit: %v", err)
	}
	var report cli.Report
	if err := json.Unmarshal(output, &report); err != nil {
		t.Fatalf("read doctor report: %v", err)
	}
	for _, check := range report.Checks {
		if check.ID != "openbao.tls.handshake" {
			continue
		}
		wantStatus, wantMessage := cli.CheckPass, "policy=require-hybrid version=TLS 1.3 group=X25519MLKEM768"
		if !hybrid {
			wantStatus, wantMessage = cli.CheckFail, "tls_failed"
		}
		if check.Status == wantStatus && strings.Contains(check.Message, wantMessage) {
			t.Log(check.Message)
			return
		}
		t.Fatalf("unexpected handshake result: %s %s", check.Status, check.Message)
	}
	t.Fatal("missing OpenBao TLS handshake result")
}
