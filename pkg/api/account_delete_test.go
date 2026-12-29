package api_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// The request names the confirmed shared projects by ID; none is omitted.
func TestDeleteAccountRequestJSON(t *testing.T) {
	req := api.DeleteAccountRequest{CurrentPassword: "pw", ConfirmEmail: "a@example.com"}
	if got, want := mustJSON(t, req), `{"current_password":"pw","confirm_email":"a@example.com"}`; got != want {
		t.Errorf("no shared projects: %s, want %s", got, want)
	}
	req.DeleteSharedProjectIDs = []protocol.ProjectID{"p2", "p1"}
	if got, want := mustJSON(t, req),
		`{"current_password":"pw","confirm_email":"a@example.com","delete_shared_project_ids":["p2","p1"]}`; got != want {
		t.Errorf("shared projects: %s, want %s", got, want)
	}
}

func TestValidateSharedProjectIDs(t *testing.T) {
	ids := func(n int) []protocol.ProjectID {
		out := make([]protocol.ProjectID, n)
		for i := range out {
			out[i] = protocol.ProjectID(fmt.Sprintf("proj_%d", i))
		}
		return out
	}
	for _, tc := range []struct {
		name string
		ids  []protocol.ProjectID
		want string // part of the error; "" is valid
	}{
		{"nil", nil, ""},
		{"empty", []protocol.ProjectID{}, ""},
		{"two", ids(2), ""},
		{"at the cap", ids(api.MaxDeleteSharedProjectIDs), ""},
		{"over the cap", ids(api.MaxDeleteSharedProjectIDs + 1), "at most 1000"},
		{"duplicate", []protocol.ProjectID{"p1", "p2", "p1"}, "[2] is a duplicate"},
		{"empty ID", []protocol.ProjectID{"p1", ""}, "[1] is not a project ID"},
		{"colon", []protocol.ProjectID{"a:b"}, "[0] is not a project ID"},
		{"dot segment", []protocol.ProjectID{"a/../b"}, "[0] is not a project ID"},
	} {
		err := api.DeleteAccountRequest{DeleteSharedProjectIDs: tc.ids}.ValidateSharedProjectIDs()
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestAccountDeletionJSON(t *testing.T) {
	if got, want := mustJSON(t, api.AccountDeletionPreview{}),
		`{"deleted_projects":[],"transferred_projects":[],"shared_projects":[],"left_memberships":[]}`; got != want {
		t.Errorf("empty preview: %s, want %s", got, want)
	}
	if got, want := mustJSON(t, api.AccountDeletionPreview{
		DeletedProjects:     []api.ProjectName{{ID: "p1", Name: "Solo"}},
		TransferredProjects: []api.TransferredProject{{ID: "p2", Name: "Team", NewOwnerEmail: "bob@example.com"}},
		SharedProjects:      []api.SharedProject{{ID: "p3", Name: "Shared"}},
		LeftMemberships:     []api.LeftMembership{{ProjectID: "p4", ProjectName: "Bob's", Role: api.RoleEditor, OwnerEmail: "bob@example.com"}},
	}), `{"deleted_projects":[{"id":"p1","name":"Solo"}],`+
		`"transferred_projects":[{"id":"p2","name":"Team","new_owner_email":"bob@example.com"}],`+
		`"shared_projects":[{"id":"p3","name":"Shared","other_members":[]}],`+
		`"left_memberships":[{"project_id":"p4","project_name":"Bob's","role":"editor","owner_email":"bob@example.com"}]}`; got != want {
		t.Errorf("preview: %s, want %s", got, want)
	}
	// Emails the caller may not see are omitted, not sent empty.
	if got, want := mustJSON(t, api.AccountDeletionPreview{
		TransferredProjects: []api.TransferredProject{{ID: "p2", Name: "Team"}},
		LeftMemberships:     []api.LeftMembership{{ProjectID: "p4", ProjectName: "Bob's", Role: api.RoleViewer}},
	}), `{"deleted_projects":[],"transferred_projects":[{"id":"p2","name":"Team"}],"shared_projects":[],`+
		`"left_memberships":[{"project_id":"p4","project_name":"Bob's","role":"viewer"}]}`; got != want {
		t.Errorf("preview without emails: %s, want %s", got, want)
	}
	if got, want := mustJSON(t, api.DeleteAccountConflict{ErrorResponse: api.NewError(api.CodeConflict, "shared", "")}),
		`{"error":{"code":"conflict","message":"shared"},"shared_projects":[]}`; got != want {
		t.Errorf("conflict: %s, want %s", got, want)
	}
}
