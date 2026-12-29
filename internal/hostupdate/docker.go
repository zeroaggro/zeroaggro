package hostupdate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"regexp"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/atomicfile"
	"github.com/zeroaggro/zeroaggro/internal/updatestate"
)

// Limits of the Docker adapter.
const (
	// dockerTimeout bounds one docker CLI call other than a pull.
	dockerTimeout = 2 * time.Minute
	// pullTimeout bounds one docker pull.
	pullTimeout = 30 * time.Minute
	// readyTimeout bounds one readiness request.
	readyTimeout = 5 * time.Second
	// maxOutput bounds what is kept of a command's stdout; maxStderr of
	// its stderr (for the error message).
	maxOutput = 4 << 20
	maxStderr = 2 << 10
	// maxReadyBody bounds a readiness answer.
	maxReadyBody = 4 << 10
	// versionLabel is the OCI label the release images carry.
	versionLabel = "org.opencontainers.image.version"
)

var (
	containerIDRE = regexp.MustCompile(`^[0-9a-f]{12,64}$`)
	statusRE      = regexp.MustCompile(`^[a-z_]{1,32}$`)
)

// commandRunner runs argv (argv[0] an absolute path, no shell) with env
// and returns its stdout. It is the Docker adapter's internal seam: the
// tests assert the exact argv.
type commandRunner interface {
	Run(ctx context.Context, argv, env []string) ([]byte, error)
}

// Docker is the real Runtime: the docker CLI with fixed argument lists
// (no shell) and a fixed environment, Compose for the one service, and an
// HTTP GET for readiness. Before every command it checks the docker
// installation (dockerHost.check) and, for Compose, the project
// (checkProject). Use one Docker per run: it checks the Compose version
// once.
type Docker struct {
	cfg  Config
	run  commandRunner
	http *http.Client
	host dockerHost
	// versionChecked is set once the Compose version passed.
	versionChecked bool
	// self is the updater's own container ID in the sidecar mode
	// (RefuseContainer).
	self string
}

// RefuseContainer makes every command that needs the service's container
// fail when that container is id: the updater's own container, in the
// sidecar mode (docs/host-updater.md, "Sidecar"). The updater must never
// stop or replace itself, least of all with a release image.
func (d *Docker) RefuseContainer(id string) { d.self = id }

// NewDocker returns the Docker adapter for cfg. The docker CLI runs with
// the pinned PATH and the home directory of this process's user.
func NewDocker(cfg Config) *Docker {
	var home string
	if u, err := user.Current(); err == nil {
		home = u.HomeDir
	}
	return &Docker{
		cfg:  cfg,
		run:  execRunner{dir: cfg.Compose.ProjectDir},
		http: readinessClient(),
		host: dockerHost{home: home, pathDirs: strings.Split(pinnedPath, ":"), pluginDirs: systemPluginDirs},
	}
}

// readinessClient never follows redirects and never uses a proxy: the
// readiness URL is a container address on the host.
func readinessClient() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	return &http.Client{
		Transport: t,
		Timeout:   readyTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// environ checks the docker installation (dockerHost.check) and returns
// the environment of a command: nothing inherited (see pinnedPath).
func (d *Docker) environ() ([]string, error) {
	path, err := d.host.check()
	if err != nil {
		return nil, err
	}
	return []string{"PATH=" + strings.Join(path, ":"), "HOME=" + d.host.home, "DOCKER_HOST=" + pinnedDockerHost}, nil
}

// prepare checks the docker binary and the installation before a docker
// command, and the Compose version once per Docker, and returns the
// command's environment.
func (d *Docker) prepare(ctx context.Context) ([]string, error) {
	if _, err := realBinary(d.cfg.Docker); err != nil {
		return nil, trustError(codeBinaryInsecure, codePreflightFailed, "docker", err)
	}
	env, err := d.environ()
	if err != nil {
		return nil, err
	}
	if d.versionChecked {
		return env, nil
	}
	out, err := d.exec(ctx, dockerTimeout, env, d.cfg.Docker, "compose", "version", "--short")
	if err != nil {
		return nil, codedError{codeOr(err, codeComposeUnsupported), fmt.Errorf("docker compose version: %w", err)}
	}
	v, err := parseComposeVersion(string(out))
	if err != nil {
		return nil, codedError{codeComposeUnsupported, err}
	}
	if versionBelow(v, minComposeVersion) {
		return nil, codedError{codeComposeUnsupported, fmt.Errorf("docker compose %d.%d.%d is older than %d.%d.%d, which the updater needs (two --env-file)",
			v[0], v[1], v[2], minComposeVersion[0], minComposeVersion[1], minComposeVersion[2])}
	}
	d.versionChecked = true
	return env, nil
}

func (d *Docker) exec(ctx context.Context, timeout time.Duration, env []string, argv ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return d.run.Run(ctx, argv, env)
}

// docker runs "docker <args>" once the installation is checked.
func (d *Docker) docker(ctx context.Context, timeout time.Duration, args ...string) ([]byte, error) {
	env, err := d.prepare(ctx)
	if err != nil {
		return nil, err
	}
	return d.exec(ctx, timeout, env, append([]string{d.cfg.Docker}, args...)...)
}

// compose runs "docker compose" for the project after checking it
// (checkProject) and the installation. extraEnv is added to the command's
// environment.
func (d *Docker) compose(ctx context.Context, extraEnv []string, args ...string) ([]byte, error) {
	return d.composeTimeout(ctx, dockerTimeout, extraEnv, args...)
}

// composeTimeout is compose with its own bound instead of dockerTimeout.
func (d *Docker) composeTimeout(ctx context.Context, timeout time.Duration, extraEnv []string, args ...string) ([]byte, error) {
	if err := checkProject(d.cfg.Compose); err != nil {
		return nil, err
	}
	env, err := d.prepare(ctx)
	if err != nil {
		return nil, err
	}
	return d.exec(ctx, timeout, append(env, extraEnv...), d.composeArgv(args...)...)
}

// composeArgv names every compose file and then, once it exists, the
// override file (--file also turns off COMPOSE_FILE and the search for
// compose.override.yaml; a later file's image wins), and the project's
// env file.
func (d *Docker) composeArgv(args ...string) []string {
	return d.composeArgvFiles(true, args...)
}

// composeArgvFiles is composeArgv, without the override file unless
// withOverride.
func (d *Docker) composeArgvFiles(withOverride bool, args ...string) []string {
	c := d.cfg.Compose
	argv := []string{d.cfg.Docker, "compose", "--project-directory", c.ProjectDir}
	for _, f := range c.Files {
		argv = append(argv, "--file", f)
	}
	if _, err := os.Lstat(c.OverrideFile); withOverride && err == nil {
		argv = append(argv, "--file", c.OverrideFile)
	}
	argv = append(argv, "--env-file", c.EnvFile)
	return append(argv, args...)
}

// Preflight implements Runtime: the Compose project (checkProject), the
// docker installation and Compose version, that the compose files define
// the service (checkService), that a plain "docker compose" runs the same
// project (checkPlainCompose), and the backup hook's binary.
func (d *Docker) Preflight(ctx context.Context) error {
	if err := d.checkService(ctx); err != nil {
		return err
	}
	if err := d.checkPlainCompose(ctx); err != nil {
		return err
	}
	if _, err := realBinary(d.cfg.BackupCommand[0]); err != nil {
		return trustError(codeBinaryInsecure, codePreflightFailed, "backup command", err)
	}
	return nil
}

// composeModel is the part of "docker compose config --format json" the
// updater reads.
type composeModel struct {
	Services map[string]struct {
		Image string `json:"image"`
	} `json:"services"`
}

// checkService asks Compose for the project without the override file:
// the compose files themselves must define the service. Otherwise the
// override file would make up a service that has nothing but an image.
func (d *Docker) checkService(ctx context.Context) error {
	if err := checkProject(d.cfg.Compose); err != nil {
		return err
	}
	env, err := d.prepare(ctx)
	if err != nil {
		return err
	}
	out, err := d.exec(ctx, dockerTimeout, env, d.composeArgvFiles(false, "config", "--format", "json")...)
	if err != nil {
		return codedError{codeOr(err, codeComposeInvalid), fmt.Errorf("docker compose config: %w", err)}
	}
	var model composeModel
	if err := json.Unmarshal(out, &model); err != nil {
		return codedError{codeComposeInvalid, fmt.Errorf("docker compose config: %w", err)}
	}
	if _, ok := model.Services[d.cfg.Compose.Service]; !ok {
		return codedError{codeComposeInvalid, fmt.Errorf("the compose files define no service %s", d.cfg.Compose.Service)}
	}
	return nil
}

// containerJSON and imageJSON are the parts of "docker inspect" the
// updater reads.
type containerJSON struct {
	ID           string `json:"Id"`
	Image        string `json:"Image"`
	RestartCount int    `json:"RestartCount"`
	State        struct {
		Running bool `json:"Running"`
	} `json:"State"`
	Config struct {
		User string `json:"User"`
	} `json:"Config"`
}

type imageJSON struct {
	ID          string   `json:"Id"`
	RepoDigests []string `json:"RepoDigests"`
	Config      struct {
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
}

// Inspect implements Runtime.
func (d *Docker) Inspect(ctx context.Context) (Container, error) {
	out, err := d.compose(ctx, nil, "ps", "--all", "--quiet", d.cfg.Compose.Service)
	if err != nil {
		return Container{}, err
	}
	ids := strings.Fields(string(out))
	switch {
	case len(ids) == 0:
		return Container{}, nil
	case len(ids) > 1:
		return Container{}, fmt.Errorf("service %s has %d containers; the updater manages exactly one", d.cfg.Compose.Service, len(ids))
	case !containerIDRE.MatchString(ids[0]):
		return Container{}, fmt.Errorf("docker compose ps printed %q, not a container ID", ids[0])
	case d.self != "" && (strings.HasPrefix(ids[0], d.self) || strings.HasPrefix(d.self, ids[0])):
		return Container{}, codedError{codePreflightFailed, fmt.Errorf("the service %s is the updater's own container %s; the updater never updates itself (compose.service must be the relay's or the cloud's service)",
			d.cfg.Compose.Service, ids[0])}
	}
	c, err := inspectOne[containerJSON](ctx, d, "container", "inspect", ids[0])
	if err != nil {
		return Container{}, err
	}
	if !containerIDRE.MatchString(c.ID) || ValidateDigest(c.Image) != nil {
		return Container{}, fmt.Errorf("docker container inspect: unexpected ID %q or image %q", c.ID, c.Image)
	}
	im, err := d.image(ctx, c.Image)
	if err != nil {
		return Container{}, err
	}
	return Container{
		ID:           c.ID,
		ImageID:      im.ID,
		Running:      c.State.Running,
		RestartCount: c.RestartCount,
		RepoDigests:  im.RepoDigests,
		Version:      im.Config.Labels[versionLabel],
		User:         c.Config.User,
	}, nil
}

// image inspects one image by ID or digest reference.
func (d *Docker) image(ctx context.Context, ref string) (imageJSON, error) {
	im, err := inspectOne[imageJSON](ctx, d, "image", "inspect", ref)
	if err != nil {
		return imageJSON{}, err
	}
	if ValidateDigest(im.ID) != nil {
		return imageJSON{}, fmt.Errorf("docker image inspect %s: unexpected ID %q", ref, im.ID)
	}
	return im, nil
}

// inspectOne runs "docker <args>" and decodes its JSON array, which must
// hold exactly one object.
func inspectOne[T any](ctx context.Context, d *Docker, args ...string) (T, error) {
	var zero T
	raw, err := d.docker(ctx, dockerTimeout, args...)
	if err != nil {
		return zero, err
	}
	var out []T
	if err := json.Unmarshal(raw, &out); err != nil {
		return zero, fmt.Errorf("docker %s: %w", strings.Join(args, " "), err)
	}
	if len(out) != 1 {
		return zero, fmt.Errorf("docker %s: %d objects, want 1", strings.Join(args, " "), len(out))
	}
	return out[0], nil
}

// Pull implements Runtime: the local image of <repository>@<digest> if
// there is one, otherwise "docker pull" of that reference. Either way the
// image must carry the digest. Skipping the pull of a present image keeps
// a rollback working while the registry is down.
func (d *Docker) Pull(ctx context.Context, ref ImageRef) (string, error) {
	if ref.IsZero() {
		return "", errors.New("pull: no image reference")
	}
	if im, err := d.image(ctx, ref.String()); err == nil && hasDigest(ref.Repository(), ref.Digest(), im.RepoDigests) {
		return im.ID, nil
	}
	if _, err := d.docker(ctx, pullTimeout, "pull", "--quiet", ref.String()); err != nil {
		return "", err
	}
	im, err := d.image(ctx, ref.String())
	if err != nil {
		return "", err
	}
	if !hasDigest(ref.Repository(), ref.Digest(), im.RepoDigests) {
		return "", fmt.Errorf("pulled image %s does not carry %s", im.ID, ref)
	}
	return im.ID, nil
}

// Switch implements Runtime. It checks the project and the docker
// installation first; then it writes the override file atomically (0600,
// only the service's image, the verified digest reference), checks that a
// plain "docker compose" now runs that image too (checkSwitched), and
// recreates the one service without touching others (--no-deps).
//
// Every failure before "compose up" starts matches ErrNotSwitched: the
// service is unchanged, and so is the override file (a failed
// checkSwitched writes the previous content back). The override file must
// exist: Preflight requires it, and a project without it was never
// checked.
func (d *Docker) Switch(ctx context.Context, ref ImageRef) error {
	if ref.IsZero() {
		return notSwitched(errors.New("switch: no image reference"))
	}
	c := d.cfg.Compose
	if err := checkProject(c); err != nil {
		return notSwitched(err)
	}
	env, err := d.prepare(ctx)
	if err != nil {
		return notSwitched(err)
	}
	previous, ok, err := updatestate.ReadFile(c.OverrideFile, maxComposeFile)
	if err == nil && !ok {
		err = fmt.Errorf("%s does not exist (docs/host-updater.md, Install)", c.OverrideFile)
	}
	if err != nil {
		return notSwitched(codedError{codeComposePlainMismatch, fmt.Errorf("the override file: %w", err)})
	}
	if err := atomicfile.Write(c.OverrideFile, overrideContent(c.Service, ref), 0o600); err != nil {
		return notSwitched(err)
	}
	if err := d.checkSwitched(ctx, env, ref); err != nil {
		if rerr := atomicfile.Write(c.OverrideFile, previous, 0o600); rerr != nil {
			// The service is unchanged, but the file names ref: not
			// ErrNotSwitched, so the caller handles it as a failed switch
			// and switches back to the previous image.
			return fmt.Errorf("%w; and restoring the override file failed: %w", err, rerr)
		}
		return notSwitched(err)
	}
	_, err = d.exec(ctx, dockerTimeout, env, d.composeArgv("up", "--detach", "--no-deps", c.Service)...)
	return err
}

// Stop implements Runtime: "docker compose stop <service>" after the
// project and installation checks, like every Compose call. Compose waits
// for the service's stop_grace_period; dockerTimeout bounds it.
func (d *Docker) Stop(ctx context.Context) error {
	_, err := d.compose(ctx, nil, "stop", d.cfg.Compose.Service)
	return err
}

// overrideContent is the override compose file: a comment and the
// service's image. The service name (serviceRE) and the reference (ref.go)
// need no YAML quoting; the reference is quoted anyway.
func overrideContent(service string, ref ImageRef) []byte {
	return []byte("# Written by zeroaggro-updater: the image it installed. Do not edit.\n" +
		"services:\n  " + service + ":\n    image: \"" + ref.String() + "\"\n")
}

// Ready implements Runtime.
func (d *Docker) Ready(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, readyTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.cfg.ReadinessURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := d.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxReadyBody+1))
	if err != nil {
		return "", err
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return "", codedError{codeReadinessNotFound, errors.New("readiness: HTTP 404: the running version has no readiness endpoint at readiness_url")}
	default:
		return "", fmt.Errorf("readiness: HTTP %d", resp.StatusCode)
	}
	// A 200 that is not the readiness JSON is something else answering the
	// path: a relay before /readyz serves its dashboard (index.html) for
	// every unknown path. That is "no endpoint" too, not "not ready".
	var v struct {
		Status *string `json:"status"`
	}
	if !isJSON(resp.Header.Get("Content-Type")) || len(body) > maxReadyBody || json.Unmarshal(body, &v) != nil || v.Status == nil {
		return "", codedError{codeReadinessNotFound, fmt.Errorf("readiness: HTTP 200 with %q, not the readiness JSON: the running version has no readiness endpoint at readiness_url", resp.Header.Get("Content-Type"))}
	}
	if !statusRE.MatchString(*v.Status) {
		return "", fmt.Errorf("readiness: status %q is not a readiness status", *v.Status)
	}
	return *v.Status, nil
}

// isJSON reports whether a Content-Type header names JSON
// (application/json, any parameters).
func isJSON(contentType string) bool {
	mt, _, err := mime.ParseMediaType(contentType)
	return err == nil && mt == "application/json"
}

// Backup implements Runtime: the configured argv, bounded by
// Config.BackupTimeout, with the same environment as docker.
func (d *Docker) Backup(ctx context.Context) error {
	env, err := d.environ()
	if err != nil {
		return err
	}
	_, err = d.exec(ctx, d.cfg.BackupTimeout, env, d.cfg.BackupCommand...)
	return err
}

// execRunner runs commands with os/exec: no shell, stdin empty. It runs
// the binary's real path after checking it (realBinary), keeping argv[0]
// as configured for multi-call binaries.
//
// Commands run in dir (the Compose project directory), where an operator
// runs "docker compose": a plain "docker compose" there reads the same
// .env and resolves COMPOSE_FILE's relative paths the same way.
type execRunner struct{ dir string }

func (r execRunner) Run(ctx context.Context, argv, env []string) ([]byte, error) {
	bin, err := realBinary(argv[0])
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%s: %w", argv[0], err)
		}
		return nil, trustError(codeBinaryInsecure, codePreflightFailed, "refusing to run "+argv[0], err)
	}
	cmd := exec.CommandContext(ctx, bin, argv[1:]...)
	cmd.Args[0] = argv[0]
	cmd.Dir = r.dir
	// Never nil: a nil Env would inherit this process's environment.
	cmd.Env = append(make([]string, 0, len(env)), env...)
	cmd.WaitDelay = 10 * time.Second
	stdout := &limitedBuffer{max: maxOutput}
	stderr := &limitedBuffer{max: maxStderr}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("%w (%w)", err, ctx.Err())
		}
		return nil, fmt.Errorf("%s: %w: %s", strings.Join(argv, " "), err, strings.TrimSpace(stderr.String()))
	}
	if stdout.truncated {
		return nil, fmt.Errorf("%s: more than %d bytes of output", strings.Join(argv, " "), maxOutput)
	}
	return stdout.Bytes(), nil
}

// limitedBuffer keeps the first max bytes written to it.
type limitedBuffer struct {
	bytes.Buffer
	max       int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.Len(); room < len(p) {
		b.truncated = true
		if room > 0 {
			b.Buffer.Write(p[:room])
		}
		return len(p), nil
	}
	return b.Buffer.Write(p)
}
