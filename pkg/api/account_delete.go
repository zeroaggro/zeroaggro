package api

import (
	"encoding/json"
	"fmt"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Account deletion bodies of the cloud's /api/v1/me routes (cloud ADR
// 0007). The relay has no accounts and does not use them.
//
// A project the caller created (its billing owner) is deleted with the
// account when nobody else is a member, passes to the longest-standing
// other owner when there is one, and otherwise blocks the deletion
// (DeleteAccountConflict) unless DeleteSharedProjectIDs names it: then it
// is deleted for everyone. Every other membership simply ends.

// ProjectName names a project.
type ProjectName struct {
	ID   protocol.ProjectID `json:"id"`
	Name string             `json:"name"`
}

// TransferredProject is a project of the caller that another owner keeps;
// NewOwnerEmail becomes its billing owner. It is omitted when the caller
// is no longer a member of the project (and so cannot see its members).
type TransferredProject struct {
	ID            protocol.ProjectID `json:"id"`
	Name          string             `json:"name"`
	NewOwnerEmail string             `json:"new_owner_email,omitempty"`
}

// SharedProject is a project of the caller with other members but no
// other owner, with those members' emails in join order.
type SharedProject struct {
	ID           protocol.ProjectID `json:"id"`
	Name         string             `json:"name"`
	OtherMembers []string           `json:"other_members"`
}

// MarshalJSON encodes OtherMembers as [] when empty.
func (p SharedProject) MarshalJSON() ([]byte, error) {
	type plain SharedProject
	q := plain(p)
	q.OtherMembers = nonNil(q.OtherMembers)
	return json.Marshal(q)
}

// LeftMembership is a membership of the caller in someone else's project.
// OwnerEmail is sent only when the caller is the project's only owner, so
// its billing owner is made owner again on deletion; otherwise it is
// omitted (the billing owner is not visible to members).
type LeftMembership struct {
	ProjectID   protocol.ProjectID `json:"project_id"`
	ProjectName string             `json:"project_name"`
	Role        Role               `json:"role"`
	OwnerEmail  string             `json:"owner_email,omitempty"`
}

// AccountDeletionPreview is the body of GET /api/v1/me/deletion: what
// DELETE /api/v1/me would do now. SharedProjects block the deletion
// unless it sends exactly their IDs as delete_shared_project_ids; then
// they are deleted too.
type AccountDeletionPreview struct {
	DeletedProjects     []ProjectName        `json:"deleted_projects"`
	TransferredProjects []TransferredProject `json:"transferred_projects"`
	SharedProjects      []SharedProject      `json:"shared_projects"`
	LeftMemberships     []LeftMembership     `json:"left_memberships"`
}

// MarshalJSON encodes every list as [] when empty.
func (r AccountDeletionPreview) MarshalJSON() ([]byte, error) {
	type plain AccountDeletionPreview
	return json.Marshal(plain{
		DeletedProjects:     nonNil(r.DeletedProjects),
		TransferredProjects: nonNil(r.TransferredProjects),
		SharedProjects:      nonNil(r.SharedProjects),
		LeftMemberships:     nonNil(r.LeftMemberships),
	})
}

// DeleteAccountRequest is the body of DELETE /api/v1/me. ConfirmEmail
// must be the account's address (any case, surrounding spaces ignored).
// The deletion is confirmed by CurrentPassword or, on the cloud (ADR
// 0016), by Passkey, a fresh passkey re-authentication; never both.
//
// DeleteSharedProjectIDs are the shared projects the user was shown
// (AccountDeletionPreview.SharedProjects) and agreed to delete for
// everyone. They must be exactly the account's shared projects when the
// deletion runs, whatever their order: one more or one fewer is a
// DeleteAccountConflict with the current list, and nothing is deleted. No
// IDs means none was agreed to.
type DeleteAccountRequest struct {
	CurrentPassword        string               `json:"current_password"`
	ConfirmEmail           string               `json:"confirm_email"`
	DeleteSharedProjectIDs []protocol.ProjectID `json:"delete_shared_project_ids,omitempty"`
	Passkey                *PasskeyProof        `json:"passkey,omitempty"`
}

// MaxDeleteSharedProjectIDs caps DeleteAccountRequest.DeleteSharedProjectIDs.
const MaxDeleteSharedProjectIDs = 1000

// ValidateSharedProjectIDs reports whether DeleteSharedProjectIDs is a
// well-formed set: at most MaxDeleteSharedProjectIDs valid project IDs,
// none twice. It does not know which projects exist.
func (r DeleteAccountRequest) ValidateSharedProjectIDs() error {
	if n := len(r.DeleteSharedProjectIDs); n > MaxDeleteSharedProjectIDs {
		return fmt.Errorf("delete_shared_project_ids has %d entries, at most %d are allowed", n, MaxDeleteSharedProjectIDs)
	}
	seen := make(map[protocol.ProjectID]struct{}, len(r.DeleteSharedProjectIDs))
	for i, id := range r.DeleteSharedProjectIDs {
		if err := id.Validate(); err != nil {
			return fmt.Errorf("delete_shared_project_ids[%d] is not a project ID", i)
		}
		if _, dup := seen[id]; dup {
			return fmt.Errorf("delete_shared_project_ids[%d] is a duplicate", i)
		}
		seen[id] = struct{}{}
	}
	return nil
}

// PasskeyProof is a finished passkey re-authentication ceremony (cloud,
// ADR 0016): the challenge_id of POST
// /api/v1/account/reauth/passkey/begin and the browser's
// PublicKeyCredential JSON of navigator.credentials.get.
type PasskeyProof struct {
	ChallengeID string          `json:"challenge_id"`
	Response    json.RawMessage `json:"response"`
}

// DeleteAccountConflict is the 409 body of DELETE /api/v1/me when the
// account's shared projects are not exactly DeleteSharedProjectIDs: the
// error envelope (CodeConflict) plus the shared projects there are now,
// possibly none.
type DeleteAccountConflict struct {
	ErrorResponse
	SharedProjects []SharedProject `json:"shared_projects"`
}

// MarshalJSON encodes SharedProjects as [] when empty.
func (c DeleteAccountConflict) MarshalJSON() ([]byte, error) {
	type plain DeleteAccountConflict
	return json.Marshal(plain{ErrorResponse: c.ErrorResponse, SharedProjects: nonNil(c.SharedProjects)})
}
