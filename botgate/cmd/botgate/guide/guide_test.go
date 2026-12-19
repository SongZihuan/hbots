package guide_test

import (
	"testing"

	"github.com/SongZihuan/hbots/botgate/cmd/botgate/guide"
)

func TestLoadYAMLAndNavigation(t *testing.T) {
	raw := []byte(`
title: Custom Course
description: Test YAML course
chapters:
  - id: c1
    title: Ch 1
    steps:
      - id: s1
        title: Step 1
        description: First
        command: server init
        expect_prefix: server init
      - id: s2
        title: Step 2
        description: Second
        command: client approve {{work_id}} --as human
        expect_prefix: client approve
  - id: c2
    title: Ch 2
    steps:
      - id: s3
        title: Step 3
        description: Third
        command: client me --as bot
`)
	c, err := guide.LoadYAML(raw)
	if err != nil {
		t.Fatalf("LoadYAML: %v", err)
	}
	st := guide.NewState(c)
	if st.CurrentStep().ID != "s1" {
		t.Fatalf("expected s1, got %s", st.CurrentStep().ID)
	}

	// Completion accepts full pasted command (`botgate demo ...`) as well as short command.
	st.RecordCommand("botgate demo server init", map[string]string{"work_id": "wrk_99"})
	if !st.IsStepCompleted("s1") {
		t.Fatalf("expected s1 to be marked complete")
	}

	if !st.NextStep() || st.CurrentStep().ID != "s2" {
		t.Fatalf("expected move to s2")
	}
	if got := st.ResolveCommand(*st.CurrentStep()); got != "client approve wrk_99 --as human" {
		t.Fatalf("unexpected resolved command: %q", got)
	}

	// Roll over into next chapter.
	if !st.NextStep() || st.CurrentChapter().ID != "c2" || st.CurrentStep().ID != "s3" {
		t.Fatalf("expected rollover to c2/s3")
	}
	if st.NextStep() {
		t.Fatalf("expected NextStep at end of course to return false")
	}

	// Roll back to previous chapter's last step.
	if !st.PrevStep() || st.CurrentChapter().ID != "c1" || st.CurrentStep().ID != "s2" {
		t.Fatalf("expected rollback to c1/s2")
	}

	if !st.JumpChapter(1) || st.CurrentChapter().ID != "c2" || st.CurrentStep().ID != "s3" {
		t.Fatalf("expected JumpChapter(1) to land on c2/s3")
	}
	if st.JumpChapter(99) {
		t.Fatalf("expected out-of-range JumpChapter to return false")
	}
}

func TestPlaceholderCourseValid(t *testing.T) {
	c := guide.DefaultPlaceholderCourse()
	st := guide.NewState(c)
	if st.CurrentChapter() == nil || st.CurrentStep() == nil {
		t.Fatalf("placeholder course must expose initial chapter and step")
	}
}
