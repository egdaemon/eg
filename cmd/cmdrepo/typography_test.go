package cmdrepo

import (
	"fmt"
	"testing"

	"github.com/egdaemon/eg/schedules"
	"github.com/stretchr/testify/require"
)

func TestTypographyScheduleState(t *testing.T) {
	require.Equal(t, "⏱", fmt.Sprintf("%v", TypographyScheduleState(&schedules.Schedule{PausedAt: "infinity"})))
	require.Equal(t, "⏱", fmt.Sprintf("%v", TypographyScheduleState(&schedules.Schedule{})))
	require.Equal(t, "⏸", fmt.Sprintf("%v", TypographyScheduleState(&schedules.Schedule{PausedAt: "2000-01-01T00:00:00Z"})))
	require.Equal(t, "⏱", fmt.Sprintf("%v", TypographyScheduleState(nil)))
}

func TestTypographySchedulePlatform(t *testing.T) {
	require.Equal(t, "linux/amd64", fmt.Sprintf("%v", TypographySchedulePlatform(&schedules.Schedule{Os: "linux", Arch: "amd64"})))
	require.Equal(t, "linux/amd64   |", fmt.Sprintf("%-14v|", TypographySchedulePlatform(&schedules.Schedule{Os: "linux", Arch: "amd64"})))
	require.Equal(t, "/", fmt.Sprintf("%v", TypographySchedulePlatform(nil)))
}
