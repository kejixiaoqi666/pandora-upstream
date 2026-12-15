package panel

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aegispanel/nodeagent/upgrade"
	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
	"google.golang.org/protobuf/proto"
)

type replayService struct {
	agent    *upgrade.Agent
	restarts int
}

func (r *replayService) Restart(context.Context, string) error {
	r.restarts++
	_, err := r.agent.MarkHealthy()
	return err
}

// 直接把真实会话解出的指令交给 Agent，跨断线重发。只替代进程交接和健康确认。
func TestUpgradeReplayAcrossSessions(t *testing.T) {
	pki := newTestPKI(t)
	id := newTestIdentity(t, pki, newServerID(), time.Now().Add(30*24*time.Hour))
	fc := newHandoffControl()
	s, _, _ := newSessionFixture(t, pki, id, fc, nil)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.StdEncoding.EncodeToString
	keys, err := upgrade.LoadKeyring(fstest.MapFS{"test.pub": {Data: []byte(enc(pub))}}, "*.pub")
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("version B")
	sha := fmt.Sprintf("%x", sha256.Sum256(data))
	manifest, err := json.Marshal(upgrade.Manifest{Schema: 1, Version: "B", Serial: 102,
		Artifacts: map[string]upgrade.Artifact{upgrade.ArchKey(runtime.GOARCH): {File: "pdnd", SHA256: sha}}})
	if err != nil {
		t.Fatal(err)
	}
	sig, err := json.Marshal(upgrade.SignatureFile{KeyID: upgrade.KeyID(pub), Sig: enc(ed25519.Sign(priv, manifest))})
	if err != nil {
		t.Fatal(err)
	}
	var downloads atomic.Int32
	httpd := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		downloads.Add(1)
		_, _ = w.Write(data)
	}))
	defer httpd.Close()
	root := t.TempDir()
	bin := filepath.Join(root, "pdnd")
	if err := os.WriteFile(bin, []byte("version A"), 0755); err != nil {
		t.Fatal(err)
	}
	a := &upgrade.Agent{Dir: filepath.Join(root, upgrade.StateSubdir), Keyring: keys, BuildSerial: 101, GOARCH: runtime.GOARCH, Transport: httpd.Client().Transport}
	service := &replayService{agent: &upgrade.Agent{Dir: a.Dir, BinarySHA256: sha}}
	h := upgrade.Helper{StateParent: root, WorkDir: t.TempDir(), BinPath: bin, Keyring: keys, BuildSerial: 101, GOARCH: runtime.GOARCH, Service: service}
	cmd := &nodev1.Upgrade{JobId: newServerID(), Manifest: manifest, Signature: sig, BinaryUrl: httpd.URL, ConfirmWithinSec: 180}
	for i, want := range []string{"", upgrade.ReasonBusy, upgrade.ReasonSerialNotNewer} {
		st := fc.takeStream(t, 5*time.Second)
		if err := st.SendWelcome(60, 30); err != nil {
			t.Fatal(err)
		}
		nextEvent(t, s, EventWelcome)
		if err := st.Send(&nodev1.SessionResponse{Body: &nodev1.SessionResponse_Command{Command: &nodev1.Command{Kind: &nodev1.Command_Upgrade{Upgrade: cmd}}}}); err != nil {
			t.Fatal(err)
		}
		u := nextEvent(t, s, EventUpgrade).Upgrade
		if !proto.Equal(u, cmd) {
			t.Fatal("重发内容变了")
		}
		st.end()
		err := a.Stage(t.Context(), upgrade.StageRequest{JobID: u.JobId, Manifest: u.Manifest, Signature: u.Signature, BinaryURL: u.BinaryUrl, ConfirmWithinSec: u.ConfirmWithinSec})
		if code, _ := upgrade.ReasonOf(err, "unexpected"); code != want {
			t.Fatalf("第 %d 次应为 %q，实际 %v", i+1, want, err)
		}
		if i == 1 {
			if err := h.Run(t.Context()); err != nil {
				t.Fatal(err)
			}
			a.BuildSerial = 102
		}
	}
	got, err := os.ReadFile(bin)
	if err != nil || string(got) != string(data) || downloads.Load() != 1 || service.restarts != 1 {
		t.Fatalf("下载 %d 次，交接 %d 次，实装 %q: %v", downloads.Load(), service.restarts, got, err)
	}
}
