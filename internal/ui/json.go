package ui

import (
	"encoding/json"
	"io"
	"time"

	"github.com/seneralkan/kubemon/internal/logs"
	"github.com/seneralkan/kubemon/internal/model"
)

// jsonOut writes NDJSON: one record per snapshot and per log line.
type jsonOut struct {
	enc   *json.Encoder
	owner map[string]string // pod name → workload key, from the latest app snapshot
}

type jsonRecord struct {
	Type     string             `json:"type"` // "snapshot", "app" or "log"
	Snapshot *model.Snapshot    `json:"snapshot,omitempty"`
	App      *model.AppSnapshot `json:"app,omitempty"`
	Log      *jsonLine          `json:"log,omitempty"`
}

// jsonLine mirrors logs.Line with lowerCamel keys.
type jsonLine struct {
	Time      time.Time `json:"time,omitzero"`
	Pod       string    `json:"pod"`
	Container string    `json:"container"`
	Text      string    `json:"text"`
	Previous  bool      `json:"previous,omitempty"`
	Err       bool      `json:"err,omitempty"`      // text is an error message, not log output
	Workload  string    `json:"workload,omitempty"` // "Deployment/api", when watching an app
}

func newJSON(w io.Writer) *jsonOut { return &jsonOut{enc: json.NewEncoder(w)} }

func (j *jsonOut) snapshot(s model.Snapshot) {
	_ = j.enc.Encode(jsonRecord{Type: "snapshot", Snapshot: &s})
}

func (j *jsonOut) app(a model.AppSnapshot) {
	j.owner = podOwners(j.owner, a)
	_ = j.enc.Encode(jsonRecord{Type: "app", App: &a})
}

func (j *jsonOut) log(l logs.Line) {
	_ = j.enc.Encode(jsonRecord{Type: "log", Log: &jsonLine{
		Time: l.Time, Pod: l.Pod, Container: l.Container, Text: l.Text, Previous: l.Previous, Err: l.Err,
		Workload: j.owner[l.Pod],
	}})
}

// podOwners adds each pod of an app to m (pod name → workload key); pods
// stay in m once gone, so their last log lines are still attributed.
func podOwners(m map[string]string, a model.AppSnapshot) map[string]string {
	if m == nil {
		m = map[string]string{}
	}
	for _, w := range a.Workloads {
		for _, p := range w.Snapshot.Pods {
			m[p.Name] = w.Summary.Key
		}
	}
	return m
}
