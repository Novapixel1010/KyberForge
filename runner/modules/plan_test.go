package modules

import "testing"

func TestDiffAndStatus(t *testing.T) {
	ff := CoreModule + "/runner/plugin/ffmpeg"
	lz := CoreModule + "/runner/plugin/lz4"
	run := []Running{{Path: ff, Core: true, Version: "v0.3.0"}, {Path: "github.com/acme/kf-x", Version: "v1.0.0"}}
	plan := Plan{CoreVersion: "v0.3.0", Modules: []PlanModule{{Path: ff}, {Path: lz}, {Path: "github.com/acme/kf-x", Version: "v1.1.0"}}}
	if err := plan.Validate(); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{ff: StatusActive, lz: StatusPendingAdd, "github.com/acme/kf-x": StatusPendingChange, "github.com/acme/other": StatusAvailable}
	for p, w := range want {
		if got := StatusOf(p, run, plan); got != w {
			t.Errorf("%s: got %s want %s", p, got, w)
		}
	}
	d := Diff(run, plan)
	if len(d) != 2 || d[0].Kind != "change" || d[1].Kind != "add" {
		t.Fatalf("diff %+v", d)
	}
	plan.Modules = []PlanModule{{Path: ff}} // drop lz4 and kf-x
	if s := StatusOf("github.com/acme/kf-x", run, plan); s != StatusPendingRemove {
		t.Fatalf("expected pending_remove, got %s", s)
	}
	if d := Diff(run, PlanFromRunning(run)); len(d) != 0 {
		t.Fatalf("plan from running must have no diff: %+v", d)
	}
}

func TestValidation(t *testing.T) {
	bad := []string{"ffmpeg", "github.com/../x", "http://github.com/x/y", "github.com/x y/z"}
	for _, p := range bad {
		if ValidatePath(p) == nil {
			t.Errorf("accepted bad path %q", p)
		}
	}
	if ValidatePath("github.com/you/kf-plugin/sub") != nil || ValidateVersion("v1.2.3-rc.1") != nil || ValidateVersion("main") != nil {
		t.Error("rejected valid input")
	}
	if ValidateVersion("v1; rm -rf /") == nil {
		t.Error("accepted shell injection in version")
	}
	p := Plan{Modules: []PlanModule{{Path: "github.com/a/b", Replace: "relative/dir"}}}
	if p.Validate() == nil {
		t.Error("replace must be ./ ../ or absolute")
	}
}
