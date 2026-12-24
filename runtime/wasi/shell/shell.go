package shell

import (
	"context"
	"fmt"
	"log"
	"math"
	"os"
	"os/user"
	"strings"
	"time"

	"github.com/logrusorgru/aurora"
	"golang.org/x/time/rate"

	_eg "github.com/egdaemon/eg"
	"github.com/egdaemon/eg/internal/envx"
	"github.com/egdaemon/eg/internal/errorsx"
	"github.com/egdaemon/eg/internal/stringsx"
	"github.com/egdaemon/eg/internal/userx"
	"github.com/egdaemon/eg/runtime/wasi/eg"
	"github.com/egdaemon/eg/runtime/wasi/egunsafe/ffiexec"
)

const (
	DefaultTimeout = 5 * time.Minute
)

// defaultRetryLimiter retries once every 200ms.
func defaultRetryLimiter() *rate.Limiter {
	return rate.NewLimiter(rate.Every(200*time.Millisecond), 1)
}

type Execer func(ctx context.Context, dir string, environ []string, cmd string, args []string) error
type entrypoint func(ctx context.Context, user string, group string, cmd string, directory string, environ []string, do Execer) (err error)

type Command struct {
	user       string
	group      string
	cmd        string
	directory  string
	environ    []string
	timeout    time.Duration
	attempts   int16
	retrylimit *rate.Limiter
	lenient    bool
	silent     bool
	entry      entrypoint
	exec       Execer
	color      aurora.Aurora
}

// enable or disable colorized log output (warnings on retries, errors on failure). default is enabled.
func (t Command) Colors(enabled bool) Command {
	t.color = aurora.NewAurora(enabled)
	return t
}

// number of attempts to make before giving up.
func (t Command) Attempts(a int16) Command {
	t.attempts = a
	return t
}

// limits how quickly attempts are retried, see Attempts. the limiter must not be nil.
func (t Command) Retry(l *rate.Limiter) Command {
	t.retrylimit = l
	return t
}

// directory to run the command in. must be a relative path.
func (t Command) Directory(d string) Command {
	t.directory = d
	return t
}

// directory to run the command in. must be a relative path.
func (t Command) Lenient(d bool) Command {
	t.lenient = d
	return t
}

// silence the warnings logged when a failure is ignored by Lenient or before a retry, see Attempts.
// the output of the command itself is not affected, and a failure that is returned is still reported.
func (t Command) Silent(d bool) Command {
	t.silent = d
	return t
}

// maximum duration for a command to run. default is 5 minutes.
func (t Command) Timeout(d time.Duration) Command {
	t.timeout = d
	return t
}

// append a set of environment variables in the form KEY=VALUE to the environment.
func (t Command) EnvironFrom(environ ...string) Command {
	t.environ = append(t.environ, environ...)
	return t
}

// append a set of environment variables in the form KEY=VALUE to the environment.
func (t Command) EnvironCopy(keysOrEnviron ...string) Command {
	t.environ = append(t.environ, envx.AutoEnviron(keysOrEnviron...)...)
	return t
}

// append a specific key/value environment variable.
func (t Command) Environ(k string, v any) Command {
	switch _v := v.(type) {
	case string:
		t.environ = append(t.environ, fmt.Sprintf("%s=%s", k, _v))
	case int8, int16, int32, int64, int:
		t.environ = append(t.environ, fmt.Sprintf("%s=%d", k, _v))
	default:
		t.environ = append(t.environ, fmt.Sprintf("%s=%v", k, _v))
	}
	return t
}

// user to run the command as
func (t Command) User(u string) Command {
	t.user = u
	return t
}

// group to run the command as
func (t Command) Group(g string) Command {
	t.group = g
	return t
}

// convience function that sets both user and group to the provided value.
func (t Command) As(u string) Command {
	t.user = u
	t.group = u
	return t
}

// specialized for As("root") which runs the command as root.
func (t Command) Privileged() Command {
	return t.As("root")
}

// specialized for As("root") which runs the command as root when true.
// allows conditional flagging privileged.
// when false the command is unchanged.
func (t Command) MaybePrivileged(b bool) Command {
	if b {
		return t.As("root")
	}
	return t
}

// Internal use only not under compatability promises.
func (t Command) UnsafeEntrypoint(e entrypoint) Command {
	t.entry = e
	return t
}

func (t Command) UnsafeExec(e Execer) Command {
	t.exec = e
	return t
}

// debug a command
func (t Command) Debug() Command {
	original := t.entry
	t.entry = func(ctx context.Context, user, group, cmd, directory string, environ []string, do Execer) (err error) {
		log.Printf("running command: '%s'\ndir(%s) u(%s):g(%s)\n%s", cmd, directory, user, group, strings.Join(environ, "\n"))
		return original(ctx, user, group, cmd, directory, environ, do)
	}
	return t
}

func (t Command) MaybeDebug(b bool) Command {
	if b {
		return t.Debug()
	}

	return t
}

// New clone the current command configuration and replace the command
// that will be executed.
func (t Command) New(cmd string) Command {
	var (
		environ = make([]string, len(t.environ))
	)

	copy(environ, t.environ)
	d := t
	d.cmd = cmd
	d.environ = environ

	return d
}

// Newf provides a simple printf form of creating commands.
func (t Command) Newf(cmd string, options ...any) Command {
	return t.New(fmt.Sprintf(cmd, options...))
}

// New create a new command with reasonable defaults.
// defaults:
//
//	timeout: 5 minutes.
func New(cmd string) Command {
	u := userx.CurrentUserOrDefault(user.User{})
	return Command{
		user:       stringsx.First(u.Username, _eg.DefaultUsername), // default user to execute commands as
		group:      stringsx.First(defaultgroup(u), _eg.DefaultUsername),
		cmd:        cmd,
		timeout:    DefaultTimeout,
		entry:      run,
		exec:       ffiexec.Command,
		attempts:   1,
		retrylimit: defaultRetryLimiter(),
		color:      aurora.NewAurora(true),
	}
}

// Newf provides a simple printf form of creating commands.
func Newf(cmd string, options ...any) Command {
	return New(fmt.Sprintf(cmd, options...))
}

// Runtime creates a Command with no specified command to run.
// and can be used as a template:
//
// tmp := shell.Runtime().Environ("FOO", "BAR")
//
// shell.Run(
//
//	tmp.New("ls -lha"),
//	tmp.New("echo hello world"),
//
// )
func Runtime() Command {
	return New("")
}

// Env creates a runtime command pre-populated with the current process environment.
//
// the Env functions of the runtime/x/wasi packages (eggolang, egyarn, egpostgresql, ...) only return the variables
// they set and do not copy the process environment. use Env to inherit it and add theirs afterwards, later entries
// win so the package's variables override inherited ones:
//
//	shell.Env().EnvironFrom(eggolang.Env()...).New("go build ./...")
//
// when a []string is needed instead of a command, use egenv.InheritEnv().
func Env() Command {
	return Runtime().EnvironFrom(os.Environ()...)
}

// Convience function for running a set of commands as an operation.
func Op(cmds ...Command) eg.OpFn {
	return func(ctx context.Context, o eg.Op) error {
		return Run(ctx, cmds...)
	}
}

// Convience function for running a set of commands in parallel as an operation.
func Parallel(cmds ...Command) eg.OpFn {
	ops := make([]eg.OpFn, 0, len(cmds))
	for _, cmd := range cmds {
		ops = append(ops, func(ctx context.Context, o eg.Op) error {
			return Run(ctx, cmd)
		})
	}
	return eg.Parallel(ops...)
}

// Run the provided commands using the operation.
func Run(ctx context.Context, cmds ...Command) error {
	for _, cmd := range cmds {
		if ts, err := time.Now(), retry(ctx, cmd, func() error {
			cctx, done := context.WithTimeout(ctx, cmd.timeout)
			defer done()
			cause := cmd.entry(cctx, cmd.user, cmd.group, cmd.cmd, cmd.directory, cmd.environ, cmd.exec)

			// name the timeout that expired, the failure of a killed command does not say why it was killed.
			// compare against the clock, the context may not have observed its own deadline yet.
			if deadline, ok := cctx.Deadline(); ok && cause != nil && !time.Now().Before(deadline) {
				if parent, ok := ctx.Deadline(); ok && !parent.After(deadline) {
					cause = errorsx.Wrap(cause, "timed out: the deadline of the context was exceeded (see the workload ttl)")
				} else {
					cause = errorsx.Wrapf(cause, "timed out: the command exceeded its timeout of %s", cmd.timeout)
				}
				log.Println(cmd.color.Red("TIMEOUT"), cause, cmd.cmd)
			}

			if cmd.lenient && cause != nil {
				if !cmd.silent {
					log.Println(cmd.color.Yellow("WARN"), "command failed, but lenient mode enable, ignoring", cause)
				}
				return nil
			} else if cause != nil {
				return cause
			}

			return nil
		}); err != nil {
			return errorsx.Wrapf(err, "%s duration(%v) shell command failed: %s", cmd.color.Red("ERROR"), time.Since(ts), cmd.cmd)
		}
	}

	return nil
}

func retry(ctx context.Context, c Command, do func() error) (err error) {
	attempts := c.attempts
	switch attempts {
	case 0, 1: // handle zero and single attempt case. 0 attempts makes no sense, so assume 1.
		return do()
	case -1: // unlimited attempts.
		attempts = math.MaxInt16
	default:
	}

	for i := int16(0); i < attempts; i++ {
		if cause := do(); cause == nil {
			return nil
		} else {
			err = errorsx.Compact(err, cause)
			if i+1 < attempts && ctx.Err() == nil && !c.silent {
				log.Println(c.color.Yellow("WARN"), fmt.Sprintf("attempt %d failed, retrying: %s", i+1, c.cmd), cause)
			}
		}

		if i+1 < attempts {
			if werr := c.retrylimit.Wait(ctx); werr != nil {
				return errorsx.Compact(err, werr)
			}
		}
	}

	return err
}

func run(ctx context.Context, user string, group string, cmd string, directory string, environ []string, exec Execer) (err error) {
	scmd := []string{"-E", "-H", "-u", user, "-g", group, "bash", "-c", cmd}
	return exec(ctx, directory, environ, "sudo", scmd)
}

// creates a recorder that allows for generating string representations of commands for tests.
func NewRecorder(cmd *Command) *Recorder {
	rec := Recorder{}
	rec.Hijack(cmd)
	return &rec
}

type Recorder struct {
	commands []string
}

func (t *Recorder) Hijack(cmd *Command) error {
	cmd.exec = t.Record
	return nil
}

func (t *Recorder) Record(ctx context.Context, dir string, environ []string, cmd string, args []string) error {
	t.commands = append(t.commands, stringsx.Join(":", dir, stringsx.Join(":", environ...), cmd, stringsx.Join(" ", args...)))
	return nil
}

func (t *Recorder) Result() string {
	if len(t.commands) == 0 {
		return ""
	}

	return t.commands[0]
}

func (t *Recorder) Results() []string {
	return t.commands
}
