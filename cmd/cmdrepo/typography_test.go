package cmdrepo

import (
	"fmt"
	"testing"

	"github.com/egdaemon/eg/schedules"
	"github.com/stretchr/testify/require"
)

func TestTypography(t *testing.T) {
	t.Run("schedule state", func(t *testing.T) {
		t.Run("not paused at infinity", func(t *testing.T) {
			require.Equal(t, "⏱", fmt.Sprintf("%v", TypographyScheduleState(&schedules.Schedule{PausedAt: "infinity"})))
		})

		t.Run("not paused when unset", func(t *testing.T) {
			require.Equal(t, "⏱", fmt.Sprintf("%v", TypographyScheduleState(&schedules.Schedule{})))
		})

		t.Run("paused when the time has passed", func(t *testing.T) {
			require.Equal(t, "⏸", fmt.Sprintf("%v", TypographyScheduleState(&schedules.Schedule{PausedAt: "2000-01-01T00:00:00Z"})))
		})

		t.Run("nil is not paused", func(t *testing.T) {
			require.Equal(t, "⏱", fmt.Sprintf("%v", TypographyScheduleState(nil)))
		})
	})

	t.Run("schedule platform", func(t *testing.T) {
		t.Run("os and architecture", func(t *testing.T) {
			require.Equal(t, "linux/amd64", fmt.Sprintf("%v", TypographySchedulePlatform(&schedules.Schedule{Os: "linux", Arch: "amd64"})))
		})

		t.Run("width is honored", func(t *testing.T) {
			require.Equal(t, "linux/amd64   |", fmt.Sprintf("%-14v|", TypographySchedulePlatform(&schedules.Schedule{Os: "linux", Arch: "amd64"})))
		})

		t.Run("nil is blank", func(t *testing.T) {
			require.Equal(t, "/", fmt.Sprintf("%v", TypographySchedulePlatform(nil)))
		})
	})
}
