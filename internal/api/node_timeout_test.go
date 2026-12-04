package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// timeoutTarget is a folder or request carrying a timeout setting, with every
// shape that reports it.
type timeoutTarget struct {
	name  string
	patch string
	reads map[string]func(t *testing.T) nodeTimeoutResponse
}

func newTimeoutTargets(t *testing.T, f teamsFixture, token, projectID string) []timeoutTarget {
	t.Helper()

	folder := f.createFolder(t, token, projectID, "Slow", nil)
	request := f.createRequest(t, token, projectID, map[string]any{"name": "Slow", "folder_id": folder.ID})

	return []timeoutTarget{
		{
			name:  "folder",
			patch: "/api/v1/folders/" + folder.ID,
			reads: map[string]func(t *testing.T) nodeTimeoutResponse{
				"folder list": func(t *testing.T) nodeTimeoutResponse {
					t.Helper()
					for _, entry := range f.listFolders(t, token, projectID) {
						if entry.ID == folder.ID {
							return entry.Timeout
						}
					}
					t.Fatalf("folder missing from list")
					return nodeTimeoutResponse{}
				},
			},
		},
		{
			name:  "request",
			patch: "/api/v1/requests/" + request.ID,
			reads: map[string]func(t *testing.T) nodeTimeoutResponse{
				"request list": func(t *testing.T) nodeTimeoutResponse {
					t.Helper()
					for _, entry := range f.listRequests(t, token, projectID) {
						if entry.ID == request.ID {
							return entry.Timeout
						}
					}
					t.Fatalf("request missing from list")
					return nodeTimeoutResponse{}
				},
				"GET /requests/{id}": func(t *testing.T) nodeTimeoutResponse {
					t.Helper()
					return f.getRequestDetail(t, token, request.ID).Timeout
				},
			},
		},
	}
}

func formatTimeout(mode string, ms *int32) string {
	if ms == nil {
		return "{" + mode + ", null}"
	}
	raw, _ := json.Marshal(*ms)
	return "{" + mode + ", " + string(raw) + "}"
}

func checkTimeoutEverywhere(t *testing.T, target timeoutTarget, wantMode string, wantMs *int32) {
	t.Helper()

	want := formatTimeout(wantMode, wantMs)
	for shape, read := range target.reads {
		got := read(t)
		if have := formatTimeout(got.Mode, got.TimeoutMs); have != want {
			t.Errorf("%s via %s = %s, want %s", target.name, shape, have, want)
		}
	}
}

func int32Ptr(v int32) *int32 { return &v }

func TestNodeTimeoutSetting(t *testing.T) {
	f, owner, _, project := newFolderProject(t, "node-timeout")

	for _, target := range newTimeoutTargets(t, f, owner.Token, project.ID) {
		t.Run(target.name, func(t *testing.T) {
			// A new node inherits, with no value.
			checkTimeoutEverywhere(t, target, "inherit", nil)

			patch := func(t *testing.T, timeout string) {
				t.Helper()
				rec := do(t, f.handler, http.MethodPatch, target.patch, `{"timeout":`+timeout+`}`, owner.Token)
				if rec.Code != http.StatusOK {
					t.Fatalf("PATCH timeout %s: status = %d (body: %s)", timeout, rec.Code, rec.Body)
				}
				// The PATCH response carries the stored setting too.
				var patched struct {
					Timeout nodeTimeoutResponse `json:"timeout"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &patched); err != nil {
					t.Fatalf("decoding PATCH response: %v", err)
				}
				var sent struct {
					Mode string `json:"mode"`
				}
				_ = json.Unmarshal([]byte(timeout), &sent)
				if patched.Timeout.Mode != sent.Mode {
					t.Errorf("PATCH %s response mode = %q", timeout, patched.Timeout.Mode)
				}
			}

			patch(t, `{"mode":"custom","timeout_ms":30000}`)
			checkTimeoutEverywhere(t, target, "custom", int32Ptr(30000))

			// Both bounds are inclusive.
			patch(t, `{"mode":"custom","timeout_ms":1000}`)
			checkTimeoutEverywhere(t, target, "custom", int32Ptr(1000))
			patch(t, `{"mode":"custom","timeout_ms":600000}`)
			checkTimeoutEverywhere(t, target, "custom", int32Ptr(600000))

			// Leaving custom nulls the stored value.
			patch(t, `{"mode":"global"}`)
			checkTimeoutEverywhere(t, target, "global", nil)

			patch(t, `{"mode":"custom","timeout_ms":5000}`)
			patch(t, `{"mode":"inherit","timeout_ms":null}`)
			checkTimeoutEverywhere(t, target, "inherit", nil)

			patch(t, `{"mode":"custom","timeout_ms":5000}`)

			const rangeMsg = "timeout.timeout_ms must be an integer from 1000 to 600000"
			refused := []struct {
				name, timeout, message string
			}{
				{"custom without a value", `{"mode":"custom"}`, `timeout.timeout_ms is required when mode is "custom"`},
				{"custom with a null value", `{"mode":"custom","timeout_ms":null}`, `timeout.timeout_ms is required when mode is "custom"`},
				{"below the range", `{"mode":"custom","timeout_ms":999}`, rangeMsg},
				{"above the range", `{"mode":"custom","timeout_ms":600001}`, rangeMsg},
				{"zero", `{"mode":"custom","timeout_ms":0}`, rangeMsg},
				{"negative", `{"mode":"custom","timeout_ms":-5000}`, rangeMsg},
				{"fractional", `{"mode":"custom","timeout_ms":1500.5}`, rangeMsg},
				{"huge", `{"mode":"custom","timeout_ms":99999999999999999999}`, rangeMsg},
				{"a string", `{"mode":"custom","timeout_ms":"30000"}`, rangeMsg},
				{"a value with another mode", `{"mode":"global","timeout_ms":30000}`, `timeout.timeout_ms must be null or absent when mode is "global"`},
				{"mode missing", `{"timeout_ms":30000}`, "timeout.mode is required"},
				{"mode unknown", `{"mode":"none"}`, "timeout.mode must be one of inherit, global, custom"},
				{"mode not a string", `{"mode":1}`, "timeout.mode must be a string"},
				{"unknown field", `{"mode":"custom","timeout_ms":5000,"seconds":5}`, "timeout.seconds is not a known field"},
				{"not an object", `30000`, "timeout must be an object"},
			}
			for _, tt := range refused {
				rec := do(t, f.handler, http.MethodPatch, target.patch, `{"timeout":`+tt.timeout+`}`, owner.Token)
				if rec.Code != http.StatusBadRequest {
					t.Errorf("%s: status = %d, want 400 (body: %s)", tt.name, rec.Code, rec.Body)
					continue
				}
				if msg := decodeEnvelope(t, rec).Error.Message; !strings.HasPrefix(msg, tt.message) {
					t.Errorf("%s: message = %q, want prefix %q", tt.name, msg, tt.message)
				}
			}
			// Nothing refused above was written.
			checkTimeoutEverywhere(t, target, "custom", int32Ptr(5000))

			// Absent and null leave it alone.
			if rec := do(t, f.handler, http.MethodPatch, target.patch, `{"name":"Renamed","timeout":null}`, owner.Token); rec.Code != http.StatusOK {
				t.Fatalf("rename: status = %d", rec.Code)
			}
			checkTimeoutEverywhere(t, target, "custom", int32Ptr(5000))
			if rec := do(t, f.handler, http.MethodPatch, target.patch, `{"timeout":null}`, owner.Token); rec.Code != http.StatusBadRequest {
				t.Errorf("null timeout alone: status = %d, want 400 (nothing to change)", rec.Code)
			}
		})
	}
}

// TestNodeTimeoutIndependentPerNode checks that a folder's timeout is stored
// on the folder only: the server never resolves the chain into its children.
func TestNodeTimeoutIndependentPerNode(t *testing.T) {
	f, owner, _, project := newFolderProject(t, "timeout-per-node")

	folder := f.createFolder(t, owner.Token, project.ID, "Parent", nil)
	child := f.createRequest(t, owner.Token, project.ID, map[string]any{"name": "Child", "folder_id": folder.ID})

	if rec := do(t, f.handler, http.MethodPatch, "/api/v1/folders/"+folder.ID,
		`{"timeout":{"mode":"custom","timeout_ms":120000}}`, owner.Token); rec.Code != http.StatusOK {
		t.Fatalf("folder PATCH: status = %d (body: %s)", rec.Code, rec.Body)
	}

	if got := f.getRequestDetail(t, owner.Token, child.ID).Timeout; got.Mode != "inherit" || got.TimeoutMs != nil {
		t.Errorf("child request timeout = %s, want {inherit, null}", formatTimeout(got.Mode, got.TimeoutMs))
	}
}

func TestCreateRejectsTimeout(t *testing.T) {
	f, owner, _, project := newFolderProject(t, "timeout-create")

	// A new node always starts at inherit; the setting is changed with PATCH.
	for name, path := range map[string]string{
		"folder":  "/api/v1/projects/" + project.ID + "/folders",
		"request": "/api/v1/projects/" + project.ID + "/requests",
	} {
		rec := do(t, f.handler, http.MethodPost, path, `{"name":"x","timeout":{"mode":"custom","timeout_ms":5000}}`, owner.Token)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s create: status = %d, want %d (body: %s)", name, rec.Code, http.StatusBadRequest, rec.Body)
		}
	}
}

// TestNodeTimeoutAccess checks the setting's PATCH is under the same access
// rule as every other node field: no access is 404, and nothing is written.
func TestNodeTimeoutAccess(t *testing.T) {
	f := newAccessMatrixFixture(t)

	folder := f.createFolder(t, f.owner.Token, f.ownerProject.ID, "Hidden", nil)
	request := f.createRequest(t, f.owner.Token, f.ownerProject.ID, map[string]any{"name": "hidden"})

	for _, caller := range []struct {
		name  string
		token string
	}{
		{"restricted member without a grant", f.limited.Token},
		{"outsider", f.outsider.Token},
	} {
		for path, message := range map[string]string{
			"/api/v1/folders/" + folder.ID:   messageFolderNotFound,
			"/api/v1/requests/" + request.ID: messageRequestNotFound,
		} {
			rec := do(t, f.handler, http.MethodPatch, path, `{"timeout":{"mode":"custom","timeout_ms":5000}}`, caller.token)
			if rec.Code != http.StatusNotFound {
				t.Errorf("%s PATCH %s: status = %d, want %d", caller.name, path, rec.Code, http.StatusNotFound)
				continue
			}
			if msg := decodeEnvelope(t, rec).Error.Message; msg != message {
				t.Errorf("%s PATCH %s: message = %q, want %q", caller.name, path, msg, message)
			}
		}
	}

	if got := f.getRequestDetail(t, f.owner.Token, request.ID).Timeout; got.Mode != "inherit" || got.TimeoutMs != nil {
		t.Errorf("hidden request timeout = %s after denied patches, want {inherit, null}", formatTimeout(got.Mode, got.TimeoutMs))
	}
	for _, entry := range f.listFolders(t, f.owner.Token, f.ownerProject.ID) {
		if entry.ID == folder.ID && (entry.Timeout.Mode != "inherit" || entry.Timeout.TimeoutMs != nil) {
			t.Errorf("hidden folder timeout = %s after denied patches", formatTimeout(entry.Timeout.Mode, entry.Timeout.TimeoutMs))
		}
	}
}
