// Command zeroaggro-sign signs ZeroAggro's release feed (ADR 0009,
// docs/release-signing.md) and helps the operator with keys.
//
// Run by the sign jobs through sudo as the zeroaggro-signer user; argv is
// validated strictly and everything else comes from the fixed config
// /etc/zeroaggro-signer/config.json (config.example.json next to this
// file):
//
//	zeroaggro-sign sign --channel edge --commit <40 hex>
//	zeroaggro-sign sign --channel stable --tag vX.Y.Z
//	zeroaggro-sign refresh --channel edge|stable
//
// They print the signed envelope JSON on stdout and nothing else; progress
// goes to stderr. Exit codes: 0 signed, 1 refused or failed, 2 usage,
// 3 superseded (a newer release is already signed; nothing to do),
// 4 nothing to refresh.
//
// The signer runs this one itself, through sudo as the unprivileged
// dashboard build user (tar of public/ui on stdin, tar of dist/ on stdout):
//
//	zeroaggro-sign build-ui --user <name> --node-dir <dir> --node-version vX.Y.Z
//
// CI signing mode (docs/release-signing.md): a job of the private repository
// that has the key in a secret signs with these. They take everything from
// argv, so sudoers must never allow them; output and exit codes as above:
//
//	zeroaggro-sign sign-ci --channel stable --tag vX.Y.Z --artifacts-dir <dir> --key-file <path>
//	               [--artifact-url-template <url>] [--live-feed-url <url>] [--repo-dir <dir>]
//	zeroaggro-sign refresh-ci --channel edge|stable --key-file <path> [--live-feed-url <url>]
//
// Operator commands (never through sudo):
//
//	zeroaggro-sign keygen -out <path>      new key (0400, never overwrites); prints key_id and public_key
//	zeroaggro-sign pubkey -key <path>      prints key_id and public_key of a key file
//	zeroaggro-sign verify -in <file> -channel edge|stable [-pubkey <base64>]...
//	                                       verifies an envelope (default: the keys compiled into this binary)
//	zeroaggro-sign edge-version --commit <40 hex> [--repo <dir>]
//	                                       prints the edge version of a commit (the edge workflow uses it)
package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"os/user"
	"strings"
	"syscall"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/release"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

const (
	exitOK           = 0
	exitFailed       = 1
	exitUsage        = 2
	exitSuperseded   = 3
	exitNothingToRef = 4
)

const usage = `usage:
  zeroaggro-sign sign --channel edge --commit <sha>
  zeroaggro-sign sign --channel stable --tag vX.Y.Z
  zeroaggro-sign refresh --channel edge|stable
  zeroaggro-sign build-ui --user <name> --node-dir <dir> --node-version vX.Y.Z   (run by the signer)
  zeroaggro-sign sign-ci --channel stable --tag vX.Y.Z --artifacts-dir <dir> --key-file <path>
                 [--artifact-url-template <url>] [--live-feed-url <url>] [--repo-dir <dir>]
  zeroaggro-sign refresh-ci --channel edge|stable --key-file <path> [--live-feed-url <url>]
  zeroaggro-sign keygen -out <path>
  zeroaggro-sign pubkey -key <path>
  zeroaggro-sign verify -in <file> -channel edge|stable [-pubkey <base64>]...
  zeroaggro-sign edge-version --commit <sha> [--repo <dir>]
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr, func() (*release.Signer, error) {
		cfg, err := release.LoadConfig(release.ConfigPath)
		if err != nil {
			return nil, err
		}
		return release.New(cfg, release.Options{Log: slog.New(slog.NewTextHandler(os.Stderr, nil))})
	})
	stop()
	os.Exit(code)
}

// newSigner builds the Signer for sign/refresh; main reads ConfigPath,
// tests inject their own.
type newSigner func() (*release.Signer, error)

func run(ctx context.Context, args []string, stdout, stderr io.Writer, mk newSigner) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return exitUsage
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "sign":
		req, err := parseSignArgs(rest)
		if err != nil {
			return usageErr(stderr, err)
		}
		return runSigner(stdout, stderr, mk, func(s *release.Signer) ([]byte, error) { return s.Sign(ctx, req) })
	case "refresh":
		ch, err := parseRefreshArgs(rest)
		if err != nil {
			return usageErr(stderr, err)
		}
		return runSigner(stdout, stderr, mk, func(s *release.Signer) ([]byte, error) { return s.Refresh(ctx, ch) })
	case "sign-ci":
		return signCI(ctx, rest, stdout, stderr, ciOptions(stderr))
	case "refresh-ci":
		return refreshCI(ctx, rest, stdout, stderr, ciOptions(stderr))
	case "build-ui":
		return buildUI(ctx, rest, os.Stdin, stdout, stderr)
	case "keygen":
		return keygen(rest, stdout, stderr)
	case "pubkey":
		return pubkey(rest, stdout, stderr)
	case "verify":
		return verify(rest, stdout, stderr)
	case "edge-version":
		return edgeVersion(ctx, rest, stdout, stderr)
	case "-h", "-help", "--help", "help":
		fmt.Fprint(stdout, usage)
		return exitOK
	}
	return usageErr(stderr, fmt.Errorf("unknown command %q", cmd))
}

func usageErr(stderr io.Writer, err error) int {
	fmt.Fprintf(stderr, "zeroaggro-sign: %v\n%s", err, usage)
	return exitUsage
}

func runSigner(stdout, stderr io.Writer, mk newSigner, op func(*release.Signer) ([]byte, error)) int {
	s, err := mk()
	if err != nil {
		fmt.Fprintf(stderr, "zeroaggro-sign: %v\n", err)
		return exitFailed
	}
	env, err := op(s)
	return printEnvelope(stdout, stderr, env, err)
}

// printEnvelope ends a signing command: the envelope on stdout, or the
// error on stderr with its exit code.
func printEnvelope(stdout, stderr io.Writer, env []byte, err error) int {
	switch {
	case errors.Is(err, release.ErrSuperseded):
		fmt.Fprintf(stderr, "zeroaggro-sign: %v\n", err)
		return exitSuperseded
	case errors.Is(err, release.ErrNothingToRefresh):
		fmt.Fprintf(stderr, "zeroaggro-sign: %v\n", err)
		return exitNothingToRef
	case err != nil:
		fmt.Fprintf(stderr, "zeroaggro-sign: refused: %v\n", err)
		return exitFailed
	}
	if _, err := fmt.Fprintf(stdout, "%s\n", env); err != nil {
		fmt.Fprintf(stderr, "zeroaggro-sign: %v\n", err)
		return exitFailed
	}
	return exitOK
}

// parseStrict parses exactly "--name value" pairs: every name must be in
// allowed and appear at most once; no "-name", "--name=value", positional
// arguments or flags the caller did not expect. sign and refresh run under
// sudo with caller-chosen argv, so nothing else may get through.
func parseStrict(args []string, allowed ...string) (map[string]string, error) {
	ok := map[string]bool{}
	for _, a := range allowed {
		ok[a] = true
	}
	out := map[string]string{}
	for i := 0; i < len(args); i += 2 {
		name, isFlag := strings.CutPrefix(args[i], "--")
		if !isFlag || !ok[name] {
			return nil, fmt.Errorf("unexpected argument %q", args[i])
		}
		if _, dup := out[name]; dup {
			return nil, fmt.Errorf("--%s given twice", name)
		}
		if i+1 >= len(args) {
			return nil, fmt.Errorf("--%s needs a value", name)
		}
		out[name] = args[i+1]
	}
	return out, nil
}

func parseSignArgs(args []string) (release.Request, error) {
	f, err := parseStrict(args, "channel", "commit", "tag")
	if err != nil {
		return release.Request{}, err
	}
	req := release.Request{Channel: update.Channel(f["channel"]), Commit: f["commit"], Tag: f["tag"]}
	if err := req.Validate(); err != nil {
		return release.Request{}, err
	}
	return req, nil
}

func parseRefreshArgs(args []string) (update.Channel, error) {
	f, err := parseStrict(args, "channel")
	if err != nil {
		return "", err
	}
	ch := update.Channel(f["channel"])
	if ch != update.ChannelEdge && ch != update.ChannelStable {
		return "", fmt.Errorf("--channel must be edge or stable, got %q", ch)
	}
	return ch, nil
}

func ciOptions(stderr io.Writer) release.Options {
	return release.Options{Log: slog.New(slog.NewTextHandler(stderr, nil))}
}

func signCI(ctx context.Context, args []string, stdout, stderr io.Writer, opts release.Options) int {
	req, err := parseSignCIArgs(args)
	if err != nil {
		return usageErr(stderr, err)
	}
	env, err := release.SignCI(ctx, req, opts)
	return printEnvelope(stdout, stderr, env, err)
}

func refreshCI(ctx context.Context, args []string, stdout, stderr io.Writer, opts release.Options) int {
	req, err := parseRefreshCIArgs(args)
	if err != nil {
		return usageErr(stderr, err)
	}
	env, err := release.RefreshCI(ctx, req, opts)
	return printEnvelope(stdout, stderr, env, err)
}

func parseSignCIArgs(args []string) (release.CISignRequest, error) {
	f, err := parseStrict(args, "channel", "tag", "artifacts-dir", "artifact-url-template", "live-feed-url", "key-file", "repo-dir")
	if err != nil {
		return release.CISignRequest{}, err
	}
	if f["channel"] != string(update.ChannelStable) {
		return release.CISignRequest{}, fmt.Errorf("--channel must be stable, got %q", f["channel"])
	}
	req := release.CISignRequest{
		Tag:          f["tag"],
		ArtifactsDir: f["artifacts-dir"],
		ArtifactURL:  valueOr(f, "artifact-url-template", release.DefaultCIArtifactURL),
		LiveFeedURL:  valueOr(f, "live-feed-url", release.DefaultLiveFeedURL(update.ChannelStable)),
		KeyFile:      f["key-file"],
		RepoDir:      valueOr(f, "repo-dir", "."),
	}
	return req, req.Validate()
}

func parseRefreshCIArgs(args []string) (release.CIRefreshRequest, error) {
	f, err := parseStrict(args, "channel", "live-feed-url", "key-file")
	if err != nil {
		return release.CIRefreshRequest{}, err
	}
	ch := update.Channel(f["channel"])
	req := release.CIRefreshRequest{
		Channel:     ch,
		LiveFeedURL: valueOr(f, "live-feed-url", release.DefaultLiveFeedURL(ch)),
		KeyFile:     f["key-file"],
	}
	return req, req.Validate()
}

// valueOr is the flag's value, or def when it was not given.
func valueOr(f map[string]string, name, def string) string {
	if v, ok := f[name]; ok {
		return v
	}
	return def
}

// buildUI runs as the dashboard build user; its work goes below that
// user's home, not /tmp, which is often a small tmpfs. It ends every process
// of the user and empties that home, so --user must name the current user.
func buildUI(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	f, err := parseStrict(args, "user", "node-dir", "node-version")
	if err != nil {
		return usageErr(stderr, err)
	}
	b := release.UIBuild{NodeDir: f["node-dir"], NodeVersion: f["node-version"]}
	if err := b.Validate(); err != nil {
		return usageErr(stderr, err)
	}
	me, err := user.Current()
	if err != nil {
		fmt.Fprintf(stderr, "zeroaggro-sign: %v\n", err)
		return exitFailed
	}
	if me.Username != f["user"] {
		fmt.Fprintf(stderr, "zeroaggro-sign: build-ui: running as %q, not as --user %q\n", me.Username, f["user"])
		return exitFailed
	}
	b.WorkDir = me.HomeDir
	if err := release.BuildUI(ctx, b, stdin, stdout, stderr); err != nil {
		fmt.Fprintf(stderr, "zeroaggro-sign: build-ui: %v\n", err)
		return exitFailed
	}
	return exitOK
}

// flags returns a FlagSet that reports to stderr and fails on errors.
func flags(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

func parseFlags(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	return nil
}

func printKey(w io.Writer, k update.PublicKey) {
	fmt.Fprintf(w, "key_id: %s\npublic_key: %s\n", k.ID, base64.StdEncoding.EncodeToString(k.Key))
}

func keygen(args []string, stdout, stderr io.Writer) int {
	fs := flags("keygen", stderr)
	out := fs.String("out", "", "path of the new private key file (must not exist)")
	if err := parseFlags(fs, args); err != nil || *out == "" {
		return usageErr(stderr, errors.New("keygen needs -out <path>"))
	}
	pub, err := release.GenerateKeyFile(*out)
	if err != nil {
		fmt.Fprintf(stderr, "zeroaggro-sign: %v\n", err)
		return exitFailed
	}
	fmt.Fprintf(stdout, "wrote %s (mode 0400)\n", *out)
	printKey(stdout, pub)
	return exitOK
}

func pubkey(args []string, stdout, stderr io.Writer) int {
	fs := flags("pubkey", stderr)
	path := fs.String("key", "", "private key file")
	if err := parseFlags(fs, args); err != nil || *path == "" {
		return usageErr(stderr, errors.New("pubkey needs -key <path>"))
	}
	k, err := release.ReadKeyFile(*path)
	if err != nil {
		fmt.Fprintf(stderr, "zeroaggro-sign: %v\n", err)
		return exitFailed
	}
	printKey(stdout, release.PublicKeyOf(k))
	return exitOK
}

// pubkeyList collects repeated -pubkey flags.
type pubkeyList []update.PublicKey

func (l *pubkeyList) String() string { return fmt.Sprint(len(*l)) }

func (l *pubkeyList) Set(s string) error {
	raw, err := base64.StdEncoding.Strict().DecodeString(s)
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return errors.New("not a base64 Ed25519 public key")
	}
	pub := ed25519.PublicKey(raw)
	*l = append(*l, update.PublicKey{ID: update.KeyID(pub), Key: pub})
	return nil
}

func verify(args []string, stdout, stderr io.Writer) int {
	fs := flags("verify", stderr)
	in := fs.String("in", "", "envelope file")
	channel := fs.String("channel", "", "edge or stable")
	var keys pubkeyList
	fs.Var(&keys, "pubkey", "trusted public key, base64 (repeatable; default: the keys compiled into this binary)")
	if err := parseFlags(fs, args); err != nil || *in == "" || *channel == "" {
		return usageErr(stderr, errors.New("verify needs -in <file> -channel edge|stable"))
	}
	trusted := []update.PublicKey(keys)
	if len(trusted) == 0 {
		trusted = update.TrustedKeys()
	}
	env, err := os.ReadFile(*in)
	if err != nil {
		fmt.Fprintf(stderr, "zeroaggro-sign: %v\n", err)
		return exitFailed
	}
	m, _, err := update.Verify(env, update.Channel(*channel), trusted, update.State{}, time.Now())
	if err != nil {
		fmt.Fprintf(stderr, "zeroaggro-sign: %s does not verify: %v\n", *in, err)
		return exitFailed
	}
	fmt.Fprintf(stdout, "ok: %s %s (commit %s)\nserial %d, issued %s, expires %s\n",
		m.Channel, m.Version, m.Commit, m.Serial, m.IssuedAt.Format(time.RFC3339), m.ExpiresAt.Format(time.RFC3339))
	fmt.Fprintf(stdout, "protocol %d..%d, security_forced %v, min_update_from %q\n",
		m.Protocol.MinSupported, m.Protocol.Version, m.SecurityForced, m.MinUpdateFrom)
	for _, a := range m.Artifacts {
		fmt.Fprintf(stdout, "artifact %s %s/%s %d bytes sha256 %s\n", a.Component, a.OS, a.Arch, a.Size, a.SHA256)
	}
	for _, im := range m.Images {
		fmt.Fprintf(stdout, "image %s %s:%s %s [%s]\n", im.Component, im.Repository, im.Tag, im.Digest, strings.Join(im.Platforms, " "))
	}
	return exitOK
}

func edgeVersion(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flags("edge-version", stderr)
	commit := fs.String("commit", "", "commit (40 lowercase hex)")
	repo := fs.String("repo", ".", "git repository (work tree or bare) with tags")
	if err := parseFlags(fs, args); err != nil || *commit == "" {
		return usageErr(stderr, errors.New("edge-version needs --commit <sha>"))
	}
	v, err := release.EdgeVersion(ctx, *repo, *commit)
	if err != nil {
		fmt.Fprintf(stderr, "zeroaggro-sign: %v\n", err)
		return exitFailed
	}
	fmt.Fprintln(stdout, v)
	return exitOK
}
