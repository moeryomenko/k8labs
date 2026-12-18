// Command classifier prints only an allowlisted qualification stage.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
)

func stage(path string) string {
	allowed := map[string]bool{"settings": true, "session": true, "deadline": true, "artifacts": true, "lease": true, "nodes": true, "namespace": true, "default-scheduler": true, "capacity": true, "binding": true, "scheduler-start": true, "least": true, "most": true, "restore": true}
	f, err := os.Open(path)
	if err != nil {
		return "invalid-failure"
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil || len(b) > 65536 {
		return "invalid-failure"
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(b, &fields) != nil || len(fields) != 4 || fields["format"] == nil || fields["stage"] == nil || fields["success"] == nil || fields["cleanup_verified"] == nil {
		return "invalid-failure"
	}
	var v struct {
		Format  string `json:"format"`
		Stage   string `json:"stage"`
		Success *bool  `json:"success"`
		Cleanup *bool  `json:"cleanup_verified"`
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(&v) != nil || v.Format != "k8labs.single-placement-failure/v1" || v.Success == nil || *v.Success || v.Cleanup == nil || *v.Cleanup || !allowed[v.Stage] {
		return "invalid-failure"
	}
	return v.Stage
}
func main() {
	s := "invalid-failure"
	if len(os.Args) == 2 {
		s = stage(os.Args[1])
	}
	fmt.Println("SINGLE-ERROR qualification-stage=" + s)
}
