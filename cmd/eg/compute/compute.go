package compute

import "github.com/egdaemon/eg/cmd/cmdsession"

type Cmd struct {
	cmdsession.ComputeSession
	Builtin    cmdbuiltin    `cmd:"" help:"EXPERIMENTAL: run builtin workloads like cache clearing and standalone containers/wasi workloads"`
	Cache      cmdCache      `cmd:"" help:"manage the runner workload cache"`
	Archive    archive       `cmd:"" help:"compiles and creates a workload tar archive from manual inspection/storage"`
	Spooled    spooled       `cmd:"" help:"EXPERIMENTAL: run a workload archive read from stdin through the daemon's spool and queue, i.e. eg compute archive <module> | eg compute spooled"`
	Upload     upload        `cmd:"" help:"compiles and uploads a workload to the cluster"`
	Watch      watch         `cmd:"" help:"follow the logs and result of an enqueued workload by id"`
	Download   download      `cmd:"" help:"download the logs or analytics of a workload by id"`
	Cancel     cancel        `cmd:"" help:"cancel an enqueued or running workload by id"`
	Run        run           `cmd:"" name:"run" help:"enqueue one of the repository's scheduled workloads now" hidden:"true"`
	Local      local         `cmd:"" help:"execute the interpreter on the given directory"`
	Baremetal  baremetal     `cmd:"" help:"execute the interpreter on the given directory within the host itself, inherently unsafe"`
	Serve      serve         `cmd:"" help:"run a service within eg, automiacally uses builds and loads the nearest containerfile, from the workload up to the module directory, and .eg.env if it exists"`
	Sessions   sessionsCmd   `cmd:"" name:"sessions" help:"the workloads run with 'eg compute serve' and 'eg compute local', running and previous"`
	LAN        lanCmd        `cmd:"" name:"lan" help:"manage compute systems on your local network"`
	Pub        pubCmd        `cmd:"" name:"pub" help:"manage compute systems on your account"`
	Repository repositoryCmd `cmd:"" name:"repository" aliases:"repo" help:"show the compute settings of the repository, its account and whether it may use shared runners"`
	History    historyCmd    `cmd:"" name:"history" help:"list the completed workloads of the account, result is ✔ completed, ✖ failed or ⏹ cancelled"`
	Ls         lsCmd         `cmd:"" name:"ls" help:"list the active workloads of the account, state is ⏸ queued or ▶ running"`
	Containers c8scmds       `cmd:"" name:"containers" aliases:"c8s" help:"EXPERIMENTAL: build and upload a container file workload to the cluster"`
}
