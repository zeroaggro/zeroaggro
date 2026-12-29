package api

// Account request and response bodies of the cloud's /api/v1/auth routes
// (cloud ADR 0005). The relay has no accounts and does not use them.

// AccountStatus is what an accepted account-mail request reports; it is
// the same whether or not the address has an account.
type AccountStatus string

// Account statuses.
const (
	// StatusVerificationSent: POST /auth/register and
	// /auth/resend-verification accepted the request.
	StatusVerificationSent AccountStatus = "verification_sent"
	// StatusResetSent: POST /auth/forgot-password accepted the request.
	StatusResetSent AccountStatus = "reset_sent"
)

// StatusResponse is the 202 body of every accepted register,
// resend-verification and forgot-password request.
type StatusResponse struct {
	Status AccountStatus `json:"status"`
}

// EmailRequest is the body of POST /auth/forgot-password and
// /auth/resend-verification.
type EmailRequest struct {
	Email string `json:"email"`
}

// ResetPasswordRequest is the body of POST /auth/reset-password: the
// token from the reset mail and the new password. It needs no session and
// answers 204 without one; the user then signs in.
type ResetPasswordRequest struct {
	Token    string `json:"token"`
	Password string `json:"password"`
}

// ChangePasswordRequest is the body of POST /auth/change-password, for a
// signed-in user with a verified address. It answers 204; the calling
// session stays, every other session ends.
type ChangePasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}
