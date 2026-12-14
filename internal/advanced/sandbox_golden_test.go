package advanced

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestWorkerSandboxGolden(t *testing.T) {
	for _, tt := range []struct {
		name              string
		tun, ssh, forward bool
	}{
		{name: "userspace"},
		{name: "tun", tun: true, forward: true},
		{name: "tun-ssh", tun: true, ssh: true, forward: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := record{Installation: "test-install", Worker: "test-worker", Volume: "test-volume", Nonce: "test-nonce", Template: template{
				Image: "fixture.example/worker:test", Network: "test-network", TUN: tt.tun, SSH: tt.ssh, Forward: tt.forward,
			}}
			// Canonical JSON keeps the fixture reviewable without depending on
			// Go struct field order when serializing the Docker request.
			raw, err := json.Marshal(r.spec())
			if err != nil {
				t.Fatal(err)
			}
			var document map[string]any
			if err := json.Unmarshal(raw, &document); err != nil {
				t.Fatal(err)
			}
			got, err := json.MarshalIndent(document, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			want, err := os.ReadFile(filepath.Join("testdata", "sandbox-"+tt.name+".json"))
			if err != nil {
				t.Fatal(err)
			}
			if string(got)+"\n" != string(want) {
				t.Errorf("worker sandbox changed:\n%s", got)
			}
		})
	}
}
