package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/wyx2685/v2node/common/trafficjournal"
)

func TestTrafficReconciliationRequiresExplicitDecision(t *testing.T) {
	dir := t.TempDir()
	panel := "https://panel.example.test"
	journal, err := trafficjournal.Open(dir, panel, 5)
	if err != nil {
		t.Fatal(err)
	}
	id, err := journal.Store([]byte("{\"7\":[10,20]}"))
	if err != nil {
		t.Fatal(err)
	}
	batch, err := journal.Next()
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.StageLegacy(batch); err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(t.TempDir(), "config.json")
	config, _ := json.Marshal(map[string]any{"Nodes": []any{map[string]any{
		"ApiHost": panel, "NodeID": 5, "ApiKey": "fixture", "TrafficCacheDir": dir,
	}}})
	if err := os.WriteFile(configPath, config, 0600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	command.SetOut(&output)
	t.Cleanup(func() { command.SetOut(nil); command.SetArgs(nil) })
	command.SetArgs([]string{"traffic", "list", "-c", configPath, "--node", "5"})
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(output.Bytes(), []byte(id)) || !bytes.Contains(output.Bytes(), []byte("\"7\"")) {
		t.Fatalf("traffic list omitted batch details: %s", output.String())
	}
	command.SetArgs([]string{"traffic", "resolve", "-c", configPath, "--node", "5", "--batch", id, "--decision", "retry"})
	if err := command.Execute(); err == nil {
		t.Fatal("reconciliation succeeded without --confirm")
	}
	command.SetArgs([]string{"traffic", "resolve", "-c", configPath, "--node", "5", "--batch", id, "--decision", "retry", "--confirm"})
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	journal, err = trafficjournal.Open(dir, panel, 5)
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	if batch, err := journal.Next(); err != nil || batch == nil || batch.ID != id {
		t.Fatalf("reconciled batch not ready: %#v, %v", batch, err)
	}
}
