package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/zeroaggro/zeroaggro/pkg/update"
)

const (
	maxManifestBody = 4 << 20
	maxConfigBlob   = 1 << 20
	maxTokenBody    = 64 << 10

	mediaOCIIndex     = "application/vnd.oci.image.index.v1+json"
	mediaOCIManifest  = "application/vnd.oci.image.manifest.v1+json"
	mediaDockerList   = "application/vnd.docker.distribution.manifest.list.v2+json"
	mediaDockerSingle = "application/vnd.docker.distribution.manifest.v2+json"
)

var manifestAccept = strings.Join([]string{mediaOCIIndex, mediaOCIManifest, mediaDockerList, mediaDockerSingle}, ", ")

// registryRepo is one image repository on an OCI registry (distribution
// API v2) with the bearer token it obtained, if any.
type registryRepo struct {
	s     *Signer
	host  string // registry host[:port]
	name  string // repository path on the host
	token string
}

// lookupImage resolves repository:tag to its manifest digest and
// platforms and requires every configured platform.
func (s *Signer) lookupImage(ctx context.Context, im ImageConfig, tag string) (update.Image, error) {
	host, name, _ := strings.Cut(im.Repository, "/")
	r := &registryRepo{s: s, host: host, name: name}
	ref := im.Repository + ":" + tag
	body, hdr, err := r.get(ctx, "/manifests/"+url.PathEscape(tag), manifestAccept, maxManifestBody)
	if err != nil {
		if isNotFound(err) {
			return update.Image{}, fmt.Errorf("release: image %s missing: %w", ref, err)
		}
		return update.Image{}, fmt.Errorf("release: image %s: %w", ref, err)
	}
	sum := sha256.Sum256(body)
	digest := "sha256:" + hex.EncodeToString(sum[:])
	if d := hdr.Get("Docker-Content-Digest"); d != "" && d != digest {
		return update.Image{}, fmt.Errorf("release: image %s: Docker-Content-Digest %s does not match the manifest bytes (%s)", ref, d, digest)
	}
	var doc struct {
		MediaType string `json:"mediaType"`
		Manifests []struct {
			Platform *ociPlatform `json:"platform"`
		} `json:"manifests"`
		Config *struct {
			Digest string `json:"digest"`
		} `json:"config"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return update.Image{}, fmt.Errorf("release: image %s: manifest: %w", ref, err)
	}
	mediaType := doc.MediaType
	if mediaType == "" {
		mediaType, _, _ = strings.Cut(hdr.Get("Content-Type"), ";")
	}
	var found []string
	switch mediaType {
	case mediaOCIIndex, mediaDockerList:
		for _, m := range doc.Manifests {
			if m.Platform == nil || m.Platform.OS == "unknown" || m.Platform.Architecture == "unknown" {
				continue // attestation manifests
			}
			found = append(found, m.Platform.String())
		}
	case mediaOCIManifest, mediaDockerSingle:
		if doc.Config == nil {
			return update.Image{}, fmt.Errorf("release: image %s: manifest has no config", ref)
		}
		p, err := r.configPlatform(ctx, doc.Config.Digest)
		if err != nil {
			return update.Image{}, fmt.Errorf("release: image %s: %w", ref, err)
		}
		found = append(found, p.String())
	default:
		return update.Image{}, fmt.Errorf("release: image %s: unsupported manifest media type %q", ref, mediaType)
	}
	found = sortedUnique(found)
	for _, want := range im.Platforms {
		if !hasPlatform(found, want) {
			return update.Image{}, fmt.Errorf("release: image %s lacks platform %s (has %s)", ref, want, strings.Join(found, ", "))
		}
	}
	out := update.Image{Component: im.Component, Tag: tag, Digest: digest, Platforms: found}
	if im.Component != update.ComponentCloud {
		out.Repository = im.Repository // the cloud image stays private (ADR 0009)
	}
	return out, nil
}

type ociPlatform struct {
	OS           string `json:"os"`
	Architecture string `json:"architecture"`
	Variant      string `json:"variant,omitempty"`
}

func (p ociPlatform) String() string {
	s := p.OS + "/" + p.Architecture
	if p.Variant != "" {
		s += "/" + p.Variant
	}
	return s
}

// hasPlatform reports whether want (os/arch[/variant]) is in found; an
// os/arch want also matches any variant of it.
func hasPlatform(found []string, want string) bool {
	for _, f := range found {
		if f == want || strings.HasPrefix(f, want+"/") {
			return true
		}
	}
	return false
}

func sortedUnique(ss []string) []string {
	sort.Strings(ss)
	out := ss[:0]
	for i, s := range ss {
		if i == 0 || s != ss[i-1] {
			out = append(out, s)
		}
	}
	return out
}

// configPlatform fetches a single manifest's config blob, checks its
// digest and returns its platform.
func (r *registryRepo) configPlatform(ctx context.Context, digest string) (ociPlatform, error) {
	hexPart, ok := strings.CutPrefix(digest, "sha256:")
	if !ok || len(hexPart) != 64 {
		return ociPlatform{}, fmt.Errorf("config digest %q is not sha256", digest)
	}
	body, _, err := r.get(ctx, "/blobs/"+digest, "", maxConfigBlob)
	if err != nil {
		return ociPlatform{}, fmt.Errorf("config blob: %w", err)
	}
	if sum := sha256.Sum256(body); hex.EncodeToString(sum[:]) != hexPart {
		return ociPlatform{}, fmt.Errorf("config blob does not match its digest %s", digest)
	}
	var p ociPlatform
	if err := json.Unmarshal(body, &p); err != nil {
		return ociPlatform{}, fmt.Errorf("config blob: %w", err)
	}
	if p.OS == "" || p.Architecture == "" {
		return ociPlatform{}, errors.New("config blob names no os/architecture")
	}
	return p, nil
}

// get GETs https://host/v2/<name><path>, answering one Bearer challenge.
func (r *registryRepo) get(ctx context.Context, path, accept string, max int64) ([]byte, http.Header, error) {
	u := "https://" + r.host + "/v2/" + r.name + path
	header := func() http.Header {
		h := http.Header{}
		if accept != "" {
			h.Set("Accept", accept)
		}
		if r.token != "" {
			h.Set("Authorization", "Bearer "+r.token)
		}
		return h
	}
	body, hdr, err := r.s.getBody(ctx, u, max, header())
	var he *httpStatusError
	if !errors.As(err, &he) || he.code != http.StatusUnauthorized || r.token != "" {
		return body, hdr, err
	}
	if err := r.authenticate(ctx, hdr.Get("WWW-Authenticate")); err != nil {
		return nil, nil, err
	}
	return r.s.getBody(ctx, u, max, header())
}

// authenticate fetches a bearer token for pulling r from the challenge's
// realm. The configured registry credentials are sent only to a realm on
// the registry's own host.
func (r *registryRepo) authenticate(ctx context.Context, challenge string) error {
	scheme, rest, _ := strings.Cut(challenge, " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return fmt.Errorf("registry %s: unsupported auth challenge %q", r.host, challenge)
	}
	params := parseChallenge(rest)
	realm, err := url.Parse(params["realm"])
	if err != nil || realm.Scheme != "https" || realm.Host == "" {
		return fmt.Errorf("registry %s: token realm %q is not https", r.host, params["realm"])
	}
	q := realm.Query()
	if svc := params["service"]; svc != "" {
		q.Set("service", svc)
	}
	scope := params["scope"]
	if scope == "" {
		scope = "repository:" + r.name + ":pull"
	}
	q.Set("scope", scope)
	realm.RawQuery = q.Encode()
	h := http.Header{}
	if realm.Host == r.host {
		auth, err := r.s.basicAuth()
		if err != nil {
			return err
		}
		if auth != "" {
			h.Set("Authorization", auth)
		}
	}
	body, _, err := r.s.getBody(ctx, realm.String(), maxTokenBody, h)
	if err != nil {
		return fmt.Errorf("registry %s: token: %w", r.host, err)
	}
	var resp struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return fmt.Errorf("registry %s: token: %w", r.host, err)
	}
	r.token = resp.Token
	if r.token == "" {
		r.token = resp.AccessToken
	}
	if r.token == "" {
		return fmt.Errorf("registry %s: token endpoint returned no token", r.host)
	}
	return nil
}

// parseChallenge parses the auth-params of a WWW-Authenticate challenge
// (key=value or key="quoted value", comma-separated).
func parseChallenge(s string) map[string]string {
	params := map[string]string{}
	for {
		s = strings.TrimLeft(s, " ,")
		if s == "" {
			return params
		}
		key, rest, ok := strings.Cut(s, "=")
		if !ok {
			return params
		}
		key = strings.ToLower(strings.TrimSpace(key))
		var val string
		if strings.HasPrefix(rest, `"`) {
			end := strings.Index(rest[1:], `"`)
			if end < 0 {
				return params
			}
			val, s = rest[1:1+end], rest[2+end:]
		} else {
			val, s, _ = strings.Cut(rest, ",")
		}
		params[key] = val
	}
}
