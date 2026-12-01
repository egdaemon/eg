package computeapi

import (
	"fmt"
	"time"

	"github.com/egdaemon/eg/internal/langx"
	"github.com/egdaemon/eg/internal/stringsx"
	"github.com/egdaemon/eg/schedules"
)

// EnqueueOption modifies the workload built by EnqueueFromSchedule.
type EnqueueOption func(*Enqueued)

// OptionVCSCommit runs the workload against the first non blank of commitish, a commit or a branch the control
// plane resolves to its commit. schedules don't record a commit and the control plane rejects a repository workload
// without one, see gitx.AutoCommit.
func OptionVCSCommit(commitish ...string) EnqueueOption {
	return func(e *Enqueued) {
		e.VcsCommit = stringsx.FirstNonBlank(commitish...)
	}
}

// EnqueueFromSchedule the workload the scheduler enqueues for the schedule when it is due, enqueue it with PushClient.Enqueue
// to run it now. the id and account are left for the control plane to assign. the schedule's ttl is nanoseconds
// while the queue takes milliseconds, and an unset architecture and os default to amd64 and linux.
func EnqueueFromSchedule(s *schedules.Schedule, options ...EnqueueOption) *Enqueued {
	e := langx.Clone(Enqueued{
		Description: fmt.Sprintf("scheduled workload - %s", s.GetDescription()),
		Cores:       s.GetCores(),
		Memory:      s.GetMemory(),
		Vram:        s.GetVram(),
		Ttl:         uint64(time.Duration(s.GetTtl()) / time.Millisecond),
		Arch:        stringsx.FirstNonBlank(s.GetArch(), "amd64"),
		Os:          stringsx.FirstNonBlank(s.GetOs(), "linux"),
		VcsUri:      s.GetVcsUri(),
		Mimetype:    s.GetMimetype(),
		Labels:      append([]string{}, s.GetLabels()...),
		SecretUris:  append([]string{}, s.GetSecretUris()...),
		Entry:       s.GetEntry(),
	}, options...)

	return &e
}
