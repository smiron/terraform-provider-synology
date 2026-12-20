package core

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/synology-community/go-synology"
	"github.com/synology-community/terraform-provider-synology/synology/lockout"
	"github.com/synology-community/terraform-provider-synology/synology/providerdata"
	"github.com/synology-community/terraform-provider-synology/synology/webapi"
)

// The kinds of local principal a privilege, role or limit names.
const (
	principalUser  = "user"
	principalGroup = "group"
)

// principalKinds are the values a principal_type attribute takes.
var principalKinds = []string{principalUser, principalGroup}

// principalID returns the uid of a local user or the gid of a local group,
// and false when DSM has no such principal.
//
// DSM drops what a principal holds (roles, rules, limits) when the principal
// is deleted, so the resources that give a principal something keep this ID:
// a principal deleted and created again under the same name has another ID,
// and holds none of what the old one held.
func principalID(ctx context.Context, client synology.Api, typ, name string) (int64, bool, error) {
	ctx = webapi.Repeatable(ctx)
	if typ == principalGroup {
		g, found, err := (&GroupResource{client: client}).get(ctx, name)
		return g.GID, found, err
	}
	u, found, err := (&UserResource{client: client}).get(ctx, name)
	return u.UID, found, err
}

// idName is what DSM calls the ID of a kind of principal.
func idName(typ string) string {
	if typ == principalGroup {
		return "gid"
	}
	return "uid"
}

// groupsOf returns the local groups a user belongs to, the default group
// every local user is in ("users") included. A name DSM has no local user
// for, such as a directory account, belongs to no local group other than
// that default one, which is kept: the check errs towards refusing.
func groupsOf(ctx context.Context, client synology.Api, user string) ([]string, error) {
	groups, err := (&UserResource{client: client}).groups(webapi.Repeatable(ctx), user)
	if webapi.IsCode(err, userNotFound) {
		return []string{defaultGroup}, nil
	}
	if err != nil {
		return nil, err
	}
	return append(groups, defaultGroup), nil
}

// containsFold reports whether list holds name, ignoring case: DSM user and
// group names are not case-sensitive.
func containsFold(list []string, name string) bool {
	return slices.ContainsFunc(list, func(s string) bool { return strings.EqualFold(s, name) })
}

// isAdministrator reports whether a local user is a member of
// administrators.
func isAdministrator(ctx context.Context, client synology.Api, user string) (bool, error) {
	groups, err := groupsOf(ctx, client, user)
	if err != nil {
		return false, err
	}
	return containsFold(groups, lockout.AdminGroup), nil
}

// ownGroups returns the local groups the provider's own account belongs to.
func ownGroups(
	ctx context.Context,
	client synology.Api,
	opts providerdata.Options,
) ([]string, error) {
	if opts.User == "" {
		return []string{defaultGroup}, nil
	}
	groups, err := groupsOf(ctx, client, opts.User)
	if err != nil {
		return nil, fmt.Errorf(
			"reading the groups of the provider's own account %q: %w",
			opts.User,
			err,
		)
	}
	return groups, nil
}

// replacedPrincipal explains that a principal now has another ID than state
// holds.
func replacedPrincipal(typ, name string, inDSM, inState int64) string {
	return fmt.Sprintf(
		"DSM's %s %q has %s %d, but state has %d: it was deleted and created again outside Terraform, "+
			"and DSM dropped what the old one held.",
		typ,
		name,
		idName(typ),
		inDSM,
		inState,
	)
}
