package server

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	denv1 "mkm.pub/dennet/pkg/apis/den/v1alpha1"
)

func TestNextEnd(t *testing.T) {
	now := time.Now()
	hour := &metav1.Duration{Duration: time.Hour}
	recent, old := &metav1.Time{Time: now.Add(-59 * time.Minute)}, &metav1.Time{Time: now.Add(-61 * time.Minute)}
	deleting := func(d *denv1.Den) { d.DeletionTimestamp = &metav1.Time{Time: now} }
	elsewhere := func(d *denv1.Den) { d.Spec.HostName = "box" }
	for _, tc := range []struct {
		name    string
		phase   denv1.DenPhase
		endedAt *metav1.Time
		keep    *metav1.Duration
		with    func(*denv1.Den)
		want    endStep
	}{
		{"exited", denv1.DenExited, nil, hour, nil, endStamp},
		{"exited, keeps nothing", denv1.DenExited, nil, &metav1.Duration{}, nil, endStamp},
		{"exited, time not up", denv1.DenExited, recent, hour, nil, endNone},
		{"exited, time up", denv1.DenExited, old, hour, nil, endDelete},
		{"exited, keepAfterExit unset", denv1.DenExited, old, nil, nil, endNone},
		{"exited, being deleted", denv1.DenExited, old, hour, deleting, endClear},
		{"exited, other host", denv1.DenExited, old, hour, elsewhere, endNone},
		{"lost", denv1.DenLost, nil, hour, nil, endStamp},
		{"running", denv1.DenRunning, nil, hour, nil, endNone},
		{"running again", denv1.DenRunning, old, hour, nil, endClear},
		{"lost is never deleted", denv1.DenLost, old, hour, nil, endNone},
		{"failed is never deleted", denv1.DenFailed, old, hour, nil, endNone},
		{"not started yet", "", nil, hour, nil, endNone},
		{"pending", denv1.DenPending, nil, hour, nil, endNone},
	} {
		d := &denv1.Den{Spec: denv1.DenSpec{History: denv1.HistorySpec{KeepAfterExit: tc.keep}}, Status: denv1.DenStatus{Phase: tc.phase, EndedAt: tc.endedAt}}
		if tc.with != nil {
			tc.with(d)
		}
		if got := nextEnd(d, now); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}
}

// TestCleanup checks that only an Exited Den past its keepAfterExit is
// deleted, that the delete can be undone, and that one brought back gets its
// whole keepAfterExit again.
func TestCleanup(t *testing.T) {
	dir := tempDir(t)
	c, _ := run(t, Options{StateDir: dir, UndoGrace: time.Hour})
	den := func(name, history string) string {
		return `{"apiVersion":"den.mkm.pub/v1alpha1","kind":"Den","metadata":{"name":"` + name + `"},"spec":{"history":` + history + `}}`
	}
	fakeDen(t, filepath.Join(dir, "running.sock"), "")
	for _, d := range []struct{ name, history, phase string }{
		{"short", `{"keepAfterExit":"1s"}`, "Exited"},
		{"long", `{"keepAfterExit":"1h"}`, "Exited"},
		{"unset", `{}`, "Exited"},
		{"running", `{"keepAfterExit":"0s"}`, "Running"},
		{"crashed", `{"keepAfterExit":"0s"}`, "Running"},
	} {
		if code, m := do(t, c, "POST", densURL, "application/json", den(d.name, d.history)); code != 201 {
			t.Fatalf("create %s: %d %v", d.name, code, m)
		}
		if code, m := do(t, c, "PATCH", densURL+"/"+d.name+"/status", "application/merge-patch+json",
			`{"status":{"phase":"`+d.phase+`","socket":"`+filepath.Join(dir, d.name+".sock")+`"}}`); code != 200 {
			t.Fatalf("status of %s: %d %v", d.name, code, m)
		}
	}
	eventually(t, "crashed is not Lost", func() bool { return denPhase(t, c, "crashed") == "Lost" })
	// Seen on a 5 s tick.
	deadline := time.Now().Add(15 * time.Second)
	for md, _ := getDen(t, c, "short"); md["deletionTimestamp"] == nil; md, _ = getDen(t, c, "short") {
		if time.Now().After(deadline) {
			t.Fatal("short was not deleted")
		}
		time.Sleep(50 * time.Millisecond)
	}
	eventually(t, "short kept endedAt", func() bool { _, s := getDen(t, c, "short"); return s["endedAt"] == nil })
	for name, phase := range map[string]string{"long": "Exited", "unset": "Exited", "running": "Running", "crashed": "Lost"} {
		md, s := getDen(t, c, name)
		if md["deletionTimestamp"] != nil {
			t.Errorf("%s was deleted", name)
		}
		if s["phase"] != phase || (s["endedAt"] == nil) != (name == "running") {
			t.Errorf("%s: want phase %s, got %v", name, phase, s)
		}
	}

	// Undo: the same Den, kept for its whole time again.
	before, _ := getDen(t, c, "short")
	if code, m := do(t, c, "POST", densURL, "application/json", den("short", `{"keepAfterExit":"1h"}`)); code != 201 {
		t.Fatalf("bring back: %d %v", code, m)
	}
	eventually(t, "brought back without a new endedAt", func() bool { _, s := getDen(t, c, "short"); return s["endedAt"] != nil })
	if md, _ := getDen(t, c, "short"); md["deletionTimestamp"] != nil || md["uid"] != before["uid"] {
		t.Errorf("not brought back in place: %v", md)
	}
}

// getDen returns the metadata and status of a Den in namespace p.
func getDen(t *testing.T, c *http.Client, name string) (md, status map[string]any) {
	t.Helper()
	code, m := do(t, c, "GET", densURL+"/"+name, "", "")
	if code != 200 {
		t.Fatalf("GET %s: %d %v", name, code, m)
	}
	status, _ = m["status"].(map[string]any)
	return m["metadata"].(map[string]any), status
}
