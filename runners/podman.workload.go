package runners

import (
	"github.com/egdaemon/eg"
	"github.com/egdaemon/eg/internal/envx"
	"github.com/egdaemon/eg/internal/podmanx"
)

// PodmanWorkload reports whether this eg runs within a workload container or machine, as the eg that
// launched it declared, see AgentOptionPodmanWorkload and MachineOptionPodmanWorkload. its podman
// commands then run with the workload's podman configuration, see podmanx.Environ. nothing is
// detected: a host is never declared one.
func PodmanWorkload() bool {
	return podmanx.Workload()
}

// AgentOptionPodmanWorkload declares the container to be a workload container, see PodmanWorkload.
func AgentOptionPodmanWorkload() AgentOption {
	return AgentOptionEnv(eg.EnvComputePodmanWorkload, "true")
}

// MachineOptionPodmanWorkload declares the machine's module to run within a workload, see PodmanWorkload.
// root of the machine can not enter the machine's network namespace, which the netavark bridge podman
// defaults to needs: netavark: setns: Operation not permitted.
func MachineOptionPodmanWorkload() MachineOption {
	return MachineOptionEnviron(envx.Format(eg.EnvComputePodmanWorkload, "true"))
}

// PodmanWorkloadBuildOptions are the options of the container builds eg runs when PodmanWorkload.
// buildah within a user namespace always connects a build's network namespace with pasta, which then
// cannot join it: setup network: pasta failed: Couldn't open network namespace: Permission denied.
// a build shares the network namespace of the container it runs in instead, within a workload that is
// the workload's own.
func PodmanWorkloadBuildOptions() []string {
	if !PodmanWorkload() {
		return nil
	}

	return []string{"--network", "host"}
}
