package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/komiljonov/ghostman/internal/db"
)

// The timeout setting is a cascading per-node setting on folders and
// requests, like proxy: one object in the API, {mode, timeout_ms}, over the
// timeout_mode and timeout_ms columns. The server stores each node's values;
// the client resolves the chain and owns the global default.
//
//	inherit - the parent's setting, up to the client's global default
//	global  - skip ancestors, use the client's global default
//	custom  - use timeout_ms (1000..600000)
//
// timeout_ms is stored only with "custom"; any other mode nulls it.

// nodeTimeoutFields is the exact field set of the timeout object.
var nodeTimeoutFields = []string{"mode", "timeout_ms"}

// nodeTimeoutResponse is a node's stored timeout setting, unresolved.
type nodeTimeoutResponse struct {
	Mode      string `json:"mode"`
	TimeoutMs *int32 `json:"timeout_ms"`
}

func newNodeTimeoutResponse(mode string, timeoutMs *int32) nodeTimeoutResponse {
	return nodeTimeoutResponse{Mode: mode, TimeoutMs: timeoutMs}
}

// timeoutPatch is a validated timeout update: a mode, and the value to store
// with it (always nil unless the mode is "custom").
type timeoutPatch struct {
	Mode      string
	TimeoutMs *int32
}

// values returns the patch in update-parameter form: mode, whether to write
// timeout_ms at all, and the value to write. A nil patch changes nothing.
func (p *timeoutPatch) values() (mode *string, setTimeout bool, timeoutMs *int32) {
	if p == nil {
		return nil, false, nil
	}
	return &p.Mode, true, p.TimeoutMs
}

// parseTimeoutPatch validates a PATCH body's timeout object. Absent or null
// returns nil: the stored setting is unchanged.
func parseTimeoutPatch(raw json.RawMessage) (*timeoutPatch, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, errors.New("timeout must be an object with a mode")
	}

	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if !slices.Contains(nodeTimeoutFields, name) {
			return nil, fmt.Errorf("timeout.%s is not a known field; the object has only mode and timeout_ms", name)
		}
	}

	modes := strings.Join(db.TimeoutModes, ", ")

	rawMode, ok := fields["mode"]
	if !ok {
		return nil, fmt.Errorf("timeout.mode is required and must be one of %s", modes)
	}
	var mode string
	if string(rawMode) == "null" || json.Unmarshal(rawMode, &mode) != nil {
		return nil, fmt.Errorf("timeout.mode must be a string, one of %s", modes)
	}
	if !slices.Contains(db.TimeoutModes, mode) {
		return nil, fmt.Errorf("timeout.mode must be one of %s", modes)
	}

	rawMs, hasMs := fields["timeout_ms"]
	hasMs = hasMs && string(rawMs) != "null"

	if mode != db.TimeoutCustom {
		// Other modes store no value. A number there is refused rather than
		// silently dropped, so a client bug does not go unnoticed.
		if hasMs {
			return nil, fmt.Errorf("timeout.timeout_ms must be null or absent when mode is %q", mode)
		}
		return &timeoutPatch{Mode: mode}, nil
	}

	rangeMsg := fmt.Sprintf("timeout.timeout_ms must be an integer from %d to %d (milliseconds)", db.MinTimeoutMs, db.MaxTimeoutMs)
	if !hasMs {
		return nil, fmt.Errorf(`timeout.timeout_ms is required when mode is "custom"; it %s`,
			strings.TrimPrefix(rangeMsg, "timeout.timeout_ms "))
	}
	var ms int64
	if err := json.Unmarshal(rawMs, &ms); err != nil || ms < db.MinTimeoutMs || ms > db.MaxTimeoutMs {
		return nil, errors.New(rangeMsg)
	}
	value := int32(ms)

	return &timeoutPatch{Mode: mode, TimeoutMs: &value}, nil
}
