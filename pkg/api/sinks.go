package api

// The shown part of a cloud sink's config, for the kinds added with the
// sink registry (ADR 0011). The cloud's sinks API (GET .../sinks) and the
// account export (ExportSink) carry the same types, filled by one
// redaction per kind: secrets appear only as Redacted values, never in
// full. When the stored config cannot be decrypted, the block is present
// with its fields empty.

// WebhookSinkInfo is the shown part of a webhook sink's config.
type WebhookSinkInfo struct {
	// URL is the endpoint, in full.
	URL string `json:"url"`
	// Secret is the signing secret, redacted: a mask plus its last 4
	// characters. The full secret is shown once, when it is created or
	// rotated.
	Secret string `json:"secret"`
}

// Email sink transports.
const (
	// EmailTransportCloud mails project members through the server's own
	// mail setup; it never mails other addresses.
	EmailTransportCloud = "cloud"
	// EmailTransportSMTP mails fixed addresses through the project's own
	// SMTP server.
	EmailTransportSMTP = "smtp"
)

// EmailSinkInfo is the shown part of an email sink's config.
type EmailSinkInfo struct {
	// Transport is EmailTransportCloud or EmailTransportSMTP.
	Transport string `json:"transport"`
	// Members are the user IDs mailed (transport cloud), in the sinks API
	// only; their addresses are looked up at send time and never shown.
	Members []string `json:"members,omitempty"`
	// MemberCount is the number of members mailed (transport cloud), in
	// the account export only: the export holds no other user's ID.
	MemberCount *int `json:"member_count,omitempty"`
	// To are the recipient addresses (transport smtp).
	To []string `json:"to,omitempty"`
	// SMTP is the project's SMTP server (transport smtp).
	SMTP *SMTPSinkInfo `json:"smtp,omitempty"`
}

// SMTPSinkInfo is the shown part of an email sink's SMTP server.
type SMTPSinkInfo struct {
	Host string `json:"host"`
	Port int    `json:"port"`
	// TLS is "starttls" or "tls" (implicit TLS).
	TLS      string `json:"tls"`
	Username string `json:"username"`
	// Password is "••••" when one is set, "" without one. No part of it is
	// ever shown.
	Password string `json:"password"`
	From     string `json:"from"`
}

// SinkPriorities map issue severities to a push service's priority
// numbers. Each sink kind has its own valid range.
type SinkPriorities struct {
	Info     int `json:"info"`
	Warn     int `json:"warn"`
	Critical int `json:"critical"`
}

// NtfySinkInfo is the shown part of an ntfy sink's config.
type NtfySinkInfo struct {
	// ServerURL is the ntfy server's base URL, in full.
	ServerURL string `json:"server_url"`
	// Topic is the topic published to.
	Topic string `json:"topic"`
	// Token is the access token, redacted; "" when there is none.
	Token      string         `json:"token"`
	Priorities SinkPriorities `json:"priorities"`
}

// GotifySinkInfo is the shown part of a Gotify sink's config.
type GotifySinkInfo struct {
	// ServerURL is the Gotify server's base URL, in full.
	ServerURL string `json:"server_url"`
	// AppToken is the application token, redacted.
	AppToken   string         `json:"app_token"`
	Priorities SinkPriorities `json:"priorities"`
}

// PushoverSinkInfo is the shown part of a Pushover sink's config.
type PushoverSinkInfo struct {
	// UserKey is the user or group key, redacted.
	UserKey string `json:"user_key"`
	// APIToken is the application's API token, redacted.
	APIToken string `json:"api_token"`
	// Device limits delivery to one device; "" = all.
	Device     string         `json:"device"`
	Priorities SinkPriorities `json:"priorities"`
	// Emergency is set when critical issues are sent as emergency
	// (priority 2) messages.
	Emergency *PushoverEmergency `json:"emergency,omitempty"`
}

// PushoverEmergency is a Pushover sink's emergency setting.
type PushoverEmergency struct {
	RetrySec  int `json:"retry_sec"`
	ExpireSec int `json:"expire_sec"`
}
