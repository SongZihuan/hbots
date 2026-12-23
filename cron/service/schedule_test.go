package service

import (
	"testing"
	"time"

	cronv3 "github.com/robfig/cron/v3"
)

func TestExplicitLocalTimezoneStaysProcessLocal(t *testing.T) {
	sched, err := parseJobSchedule(JobSpec{Name: "poll", Schedule: "CRON_TZ=Local 0 9 * * *"}, time.UTC)
	if err != nil {
		t.Fatalf("parseJobSchedule: %v", err)
	}
	ss, ok := sched.(*cronv3.SpecSchedule)
	if !ok {
		t.Fatalf("schedule type %T", sched)
	}
	if ss.Location != time.Local {
		t.Fatalf("location = %v, want Local", ss.Location)
	}
}

func TestConfiguredLocationAppliesWithoutExplicitTimezone(t *testing.T) {
	sched, err := parseJobSchedule(JobSpec{Name: "poll", Schedule: "0 9 * * *"}, time.UTC)
	if err != nil {
		t.Fatalf("parseJobSchedule: %v", err)
	}
	ss, ok := sched.(*cronv3.SpecSchedule)
	if !ok {
		t.Fatalf("schedule type %T", sched)
	}
	if ss.Location != time.UTC {
		t.Fatalf("location = %v, want UTC", ss.Location)
	}
}
