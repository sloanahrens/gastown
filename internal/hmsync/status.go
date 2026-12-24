// Package hmsync decides from history-man's status output whether the hm sync
// patrol raises or clears its stale-sources alert (gt-z6qre.14).
package hmsync

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// AlertKey is the attention alert key the history health check raises when any
// configured source is stale or failing, or when no source is configured.
const AlertKey = "hmsync:stale"

// Source is one history-man source as `hm status --json` reports it; the
// reported fields hmsync does not decide on are ignored.
type Source struct {
	Source     string `json:"source"`
	Rig        string `json:"rig"`
	Configured bool   `json:"configured"`
	Stale      bool   `json:"stale"`
	Failing    bool   `json:"failing"`
}

// Verdict is the alert change Evaluate asks the patrol to apply; a Verdict
// with neither Raise nor Clear asks for none.
type Verdict struct {
	Raise  bool
	Clear  bool
	Detail string
}

// ParseStatus decodes `hm status --json`, which must be an object holding a
// "sources" array. Other top-level keys are ignored; a document without that
// array fails, so an unreadable status is never mistaken for a healthy one.
func ParseStatus(data []byte) ([]Source, error) {
	var doc struct {
		Sources json.RawMessage `json:"sources"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("hm status json: %w", err)
	}
	if len(doc.Sources) == 0 || bytes.Equal(bytes.TrimSpace(doc.Sources), []byte("null")) {
		return nil, errors.New("hm status json has no sources key")
	}
	var sources []Source
	if err := json.Unmarshal(doc.Sources, &sources); err != nil {
		return nil, fmt.Errorf("hm status json sources: %w", err)
	}
	return sources, nil
}

// Problems returns the problems strings a `hm status --json` document lists, in
// the order it lists them. It returns none when the document lists none or does
// not parse, so a caller names only what the report states.
func Problems(data []byte) []string {
	var doc struct {
		Problems []string `json:"problems"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil
	}
	return doc.Problems
}

// Evaluate returns the change to apply to the alert: Raise when it is inactive
// and any configured source is stale or failing, Clear when it is active and
// every configured source is fresh, and neither otherwise. A status naming no
// configured source raises whenever the alert is inactive, since nothing is
// receiving updates, and never clears, since no source can be fresh. When any
// configured source is stale or failing, Detail appends those sources as
// rig/source in status order, naming at most five and counting the rest.
func Evaluate(sources []Source, active bool) Verdict {
	var configured, stale, failing, fresh int
	var down []string
	for _, s := range sources {
		if !s.Configured {
			continue
		}
		configured++
		if s.Stale {
			stale++
		}
		if s.Failing {
			failing++
		}
		if s.Stale || s.Failing {
			down = append(down, s.Rig+"/"+s.Source)
			continue
		}
		fresh++
	}
	if configured == 0 {
		return Verdict{
			Raise:  !active,
			Detail: "no configured hm source: nothing is syncing",
		}
	}
	detail := fmt.Sprintf("%d stale, %d failing, %d fresh of %d configured hm sources",
		stale, failing, fresh, configured)
	if len(down) > 0 {
		named := strings.Join(down[:min(len(down), 5)], ", ")
		if more := len(down) - 5; more > 0 {
			named += fmt.Sprintf(", and %d more", more)
		}
		detail += ": " + named
	}
	v := Verdict{Detail: detail}
	switch {
	case !active && len(down) > 0:
		v.Raise = true
	case active && len(down) == 0:
		v.Clear = true
	}
	return v
}
