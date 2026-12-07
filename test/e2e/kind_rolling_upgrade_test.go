//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/dc-tec/openbao-kubernetes-kms/test/e2e/framework"
)

func TestKindRollingProviderUpgradeE2E(t *testing.T) {
	if !kindCIEnabled() {
		t.Skip(envKindCI + "=true is required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()
	docker := framework.EnvDefault(framework.EnvDockerBinary, "docker")
	kind := framework.EnvDefault(envKindBinary, "kind")
	kubectl := framework.EnvDefault(envKubectlBinary, "kubectl")
	baseline := os.Getenv("E2E_PROVIDER_ROLLING_BASELINE_IMAGE")
	candidate := os.Getenv(envProviderImage)
	nodeImage := os.Getenv(envKindNodeImage)
	// Kind imports Docker images by tag. Only tag the result of the immutable pull.
	baselineTag, _, pinned := strings.Cut(baseline, "@sha256:")
	if !pinned || candidate == "" || candidate == baselineTag || nodeImage == "" {
		t.Fatal("a digest-pinned baseline, a distinct candidate image and a Kind node image are required")
	}
	runDocker(t, ctx, docker, "pull", baseline)
	runDocker(t, ctx, docker, "tag", baseline, baselineTag)
	baselineVersion, candidateVersion := requireProviderImageVersionsDiffer(t, ctx, docker, baselineTag, candidate)

	cluster := fmt.Sprintf("obk-roll-%d", time.Now().UnixNano())
	contextName := "kind-" + cluster
	kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
	t.Setenv("KUBECONFIG", kubeconfig)
	t.Cleanup(func() { deleteKindCluster(t, context.Background(), kind, cluster) })
	createKindMultiControlPlaneCluster(t, ctx, kind, cluster, nodeImage, kindConvergenceControlPlaneCount)
	bao := startKindOpenBao(t, ctx)
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		if err := bao.Close(cleanupCtx); err != nil {
			t.Errorf("close OpenBao: %v", err)
		}
	})
	loadProviderImageIntoKind(t, ctx, kind, cluster, baselineTag)
	loadProviderImageIntoKind(t, ctx, kind, cluster, candidate)
	nodes := kindControlPlaneNodeNames(cluster, kindConvergenceControlPlaneCount)
	baselinePins := make(map[string]string)
	candidatePins := make(map[string]string)
	for _, node := range nodes {
		baselinePins[node] = stageKindProvider(t, ctx, docker, node, baselineTag, bao, "")
		candidatePins[node] = pinKindProviderImage(t, ctx, docker, node, candidate)
		dockerCopy(t, ctx, docker, kubeconfig, node+":"+kindDirectKubeconfig)
		waitForKindProviderSocket(t, ctx, docker, node)
		enableKindAPIServerKMS(t, ctx, docker, kubectl, contextName, node)
		waitKindDirectAPI(t, ctx, docker, node)
		assertKindProviderVersion(t, ctx, docker, node, baselineVersion)
	}

	writer := nodes[0]
	secrets := make(map[string]string)
	writeSecret := func(name, keyID string) {
		t.Helper()
		value := "rolling-upgrade-" + strconvTime(time.Now())
		createKindDirectSecret(t, ctx, docker, writer, name, value)
		envelope := assertKindEtcdEncryptedNamed(t, ctx, docker, writer, name, value)
		assertKindUpgradeEnvelopeKey(t, name, envelope, keyID)
		secrets[name] = value
	}
	checkReads := func(node string) {
		t.Helper()
		for name, value := range secrets {
			assertKindDirectRead(t, ctx, docker, node, name, value)
		}
	}
	firstKey := waitKindActiveVersion(t, ctx, docker, writer, 1)
	writeSecret("before-rotation", firstKey)
	secondKey := rotateKindUpgradeKey(t, ctx, docker, nodes, bao, firstKey)
	// Restart the writer so its next Secret cannot reuse the first cached KMS envelope.
	restartKindAPIServer(t, ctx, docker, kubectl, contextName, writer)
	waitKindDirectAPI(t, ctx, docker, writer)
	writeSecret("after-rotation", secondKey)
	t.Log("preview.3 wrote KMS v2 envelopes under two distinct Transit versions")

	replace := func(node, image, version string) {
		t.Helper()
		previous := kindProviderContainerID(t, ctx, docker, node)
		applyKindProviderImage(t, ctx, docker, node, image)
		waitForKindProviderContainerRestart(t, ctx, docker, node, previous)
		assertKindProviderVersion(t, ctx, docker, node, version)
		restartKindAPIServer(t, ctx, docker, kubectl, contextName, node)
		waitKindDirectAPI(t, ctx, docker, node)
		checkReads(node)
	}
	for _, node := range nodes {
		replace(node, candidatePins[node], candidateVersion)
		if node == writer {
			writeSecret("mixed-version-write", secondKey)
			for _, peer := range nodes[1:] {
				checkReads(peer)
			}
		}
		t.Logf("upgraded %s and verified cold reads", node)
	}
	writeSecret("candidate-write", secondKey)
	for _, node := range nodes {
		checkReads(node)
	}
	// Both binaries know the active key. Keep configuration and key versions fixed during rollback.
	for _, node := range nodes {
		replace(node, baselinePins[node], baselineVersion)
		t.Logf("rolled back %s and verified cold reads of baseline and candidate Secrets", node)
	}
}

func rotateKindUpgradeKey(
	t *testing.T, ctx context.Context, docker string, nodes []string, bao *framework.OpenBaoEnvironment, firstKey string,
) string {
	t.Helper()
	if err := bao.RotateTransitKey(ctx); err != nil {
		t.Fatalf("rotate Transit key: %v", err)
	}
	secondKey := waitKindActiveVersion(t, ctx, docker, nodes[0], 2)
	if secondKey == firstKey {
		t.Fatal("rotation retained the first key ID")
	}
	for _, node := range nodes[1:] {
		if waitKindActiveVersion(t, ctx, docker, node, 2) != secondKey {
			t.Fatalf("provider on %s did not converge on the second key ID", node)
		}
	}
	return secondKey
}

// Kubernetes stores the protobuf EncryptedObject after the provider-specific prefix.
// Field 2 is keyID. Only inspect that field so annotations or ciphertext cannot satisfy the check.
func assertKindUpgradeEnvelopeKey(t *testing.T, name string, envelope []byte, expected string) {
	t.Helper()
	payload, ok := bytes.CutPrefix(envelope, []byte("k8s:enc:kms:v2:openbao-kms-workload-a:"))
	if !ok || expected == "" {
		t.Fatalf("unexpected KMS provider prefix or empty expected key ID for Secret %s", name)
	}
	for len(payload) > 0 {
		field, typ, tagLen := protowire.ConsumeTag(payload)
		if tagLen < 0 {
			break
		}
		payload = payload[tagLen:]
		if field == 2 && typ == protowire.BytesType {
			id, size := protowire.ConsumeString(payload)
			if size < 0 || id != expected {
				t.Fatalf("Secret %s was not stored under the expected key ID", name)
			}
			return
		}
		size := protowire.ConsumeFieldValue(field, typ, payload)
		if size < 0 {
			break
		}
		payload = payload[size:]
	}
	t.Fatalf("Secret %s has no valid KMS envelope key ID", name)
}

func assertKindProviderVersion(t *testing.T, ctx context.Context, docker, node, expected string) {
	t.Helper()
	id := kindProviderContainerID(t, ctx, docker, node)
	output, err := runDockerOutput(ctx, docker, "exec", node, "crictl", "exec", id, "/bao-kms-provider", "version")
	if err != nil || strings.TrimSpace(output) != expected {
		t.Fatalf("running provider on %s does not match the selected build: %v: %s", node, err, output)
	}
}
