package api

// ServerKind names which receiver serves the API.
type ServerKind string

// Server kinds.
const (
	ServerKindRelay ServerKind = "relay"
	ServerKindCloud ServerKind = "cloud"
)

// LoginMethod names the credential POST /api/v1/auth/login expects.
type LoginMethod string

// Login methods: the relay logs in with its admin token, the cloud with
// email and password.
const (
	LoginAdminToken LoginMethod = "admin_token"
	LoginPassword   LoginMethod = "password"
)

// APIVersion is the version of this read API (ADR 0003).
const APIVersion = 1

// ServerInfo is the body of the unauthenticated GET /api/v1/server. The SPA
// reads it to pick its login form and which sink types it can offer. It
// carries nothing else: no hostname, build version or counts.
type ServerInfo struct {
	Kind       ServerKind  `json:"kind"`
	Login      LoginMethod `json:"login"`
	APIVersion int         `json:"api_version"`
	// SinkTypes are the sink types this server can create over its API,
	// sorted (the cloud: from its sink registry). Omitted when it creates
	// none: the relay's sinks live in its config file.
	SinkTypes []string `json:"sink_types,omitempty"`
	// Analytics is true when the server offers anonymous game analytics
	// (ADR 0015): the cloud. Omitted by the relay.
	Analytics bool `json:"analytics,omitempty"`
	// Passkeys is true when the server offers passkey sign-in, passkey
	// management and passkey recovery for accounts (the cloud, ADR 0016,
	// when its public URL can host them). Omitted by the relay.
	Passkeys bool `json:"passkeys,omitempty"`
	// PasswordlessSignup is true when accounts may be passkey-only: a
	// passkey sign-up and removing a password are open (the cloud's
	// rollout gate, ADR 0016). Omitted otherwise.
	PasswordlessSignup bool `json:"passwordless_signup,omitempty"`
}
