package cmdrepo

import (
	"fmt"

	"github.com/egdaemon/eg/schedules"
)

type scheduleState struct {
	s *schedules.Schedule
}

func (t scheduleState) Format(f fmt.State, verb rune) {
	v := "⏱"
	if schedules.Paused(t.s) {
		v = "⏸"
	}

	// width, precision and flags are applied to the whole value.
	_, _ = fmt.Fprintf(f, fmt.FormatString(f, 's'), v)
}

// TypographyScheduleState formats the schedule as ⏸ when it is paused, otherwise ⏱.
func TypographyScheduleState(s *schedules.Schedule) fmt.Formatter {
	return scheduleState{s: s}
}

type schedulePlatform struct {
	s *schedules.Schedule
}

func (t schedulePlatform) Format(f fmt.State, verb rune) {
	v := fmt.Sprintf("%s/%s", t.s.GetOs(), t.s.GetArch())

	// width, precision and flags are applied to the whole value.
	_, _ = fmt.Fprintf(f, fmt.FormatString(f, 's'), v)
}

// TypographySchedulePlatform formats the schedule as its operating system followed by its architecture.
func TypographySchedulePlatform(s *schedules.Schedule) fmt.Formatter {
	return schedulePlatform{s: s}
}
