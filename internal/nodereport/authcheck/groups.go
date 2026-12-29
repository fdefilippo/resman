package authcheck

import (
	"errors"
	"fmt"
	"os/user"
	"strconv"
	"strings"
)

// ErrUnknown means that the name service answered and has no such entry. Any
// other GroupResolver error means that it could not answer. Their texts omit the
// name of a user that was not found, because it can be a mistyped password.
var ErrUnknown = errors.New("unknown to the name service")

// GroupResolver reads accounts and groups from the name service.
type GroupResolver interface {
	UserID(username string) (uint32, error)
	GroupID(group string) (uint32, error)
	// Account reads the user entry once, so its UID and groups belong together.
	Account(username string) (Account, error)
}

// Account identifies a user by numbers.
type Account struct {
	UID  uint32
	GIDs []uint32 // Every group, the primary one included.
}

// resolvedGroups distinguishes unknown configured names from NSS outages.
type resolvedGroups struct {
	gids    []uint32
	unknown []string
	failure error
}

func resolveGroups(resolver GroupResolver, names []string) resolvedGroups {
	var groups resolvedGroups
	for _, name := range names {
		gid, err := resolver.GroupID(name)
		switch {
		case errors.Is(err, ErrUnknown):
			groups.unknown = append(groups.unknown, name)
		case err != nil:
			groups.failure = errors.Join(groups.failure, err)
		default:
			groups.gids = append(groups.gids, gid)
		}
	}
	return groups
}

// systemGroups uses NSS through os/user. That needs cgo, which the PAM binding
// guarantees, and a build without the osusergo tag: with it os/user reads only
// /etc/passwd and /etc/group. A test pins that build-report does not set it.
//
// NSS hides some outages: getgrouplist cannot report an error and then lists
// only the groups it found, and a module may call an outage "not found". Such a
// check is refused, never accepted.
type systemGroups struct{}

// NewGroupResolver returns the resolver of this host.
func NewGroupResolver() GroupResolver { return systemGroups{} }

func (systemGroups) UserID(username string) (uint32, error) {
	account, err := lookupUser(username)
	if err != nil {
		return 0, err
	}
	return parseID(account.Uid)
}

func (systemGroups) Account(username string) (Account, error) {
	entry, err := lookupUser(username)
	if err != nil {
		return Account{}, err
	}
	uid, err := parseID(entry.Uid)
	if err != nil {
		return Account{}, err
	}
	texts, err := entry.GroupIds()
	if err != nil {
		return Account{}, fmt.Errorf("list the groups of user %q: %w", username, err)
	}
	gids, err := groupIDs(entry.Gid, texts)
	if err != nil {
		return Account{}, err
	}
	return Account{UID: uid, GIDs: gids}, nil
}

// groupIDs includes the primary GID exactly once, wherever NSS lists it.
func groupIDs(primary string, groups []string) ([]uint32, error) {
	first, err := parseID(primary)
	if err != nil {
		return nil, err
	}
	gids := make([]uint32, 1, len(groups)+1)
	gids[0] = first
	for _, text := range groups {
		gid, err := parseID(text)
		if err != nil {
			return nil, err
		}
		if gid != first {
			gids = append(gids, gid)
		}
	}
	return gids, nil
}

func (systemGroups) GroupID(name string) (uint32, error) {
	group, err := user.LookupGroup(name)
	if _, unknown := errors.AsType[user.UnknownGroupError](err); unknown {
		return 0, fmt.Errorf("group %q is %w", name, ErrUnknown)
	}
	if err != nil {
		return 0, fmt.Errorf("look up group %q: %w", name, err)
	}
	return parseID(group.Gid)
}

func lookupUser(name string) (*user.User, error) {
	account, err := user.Lookup(name)
	if _, unknown := errors.AsType[user.UnknownUserError](err); unknown {
		return nil, fmt.Errorf("the user is %w", ErrUnknown)
	}
	if err != nil {
		return nil, lookupError(name, err)
	}
	return account, nil
}

// lookupError keeps the cause of an os/user error without the user name.
func lookupError(name string, err error) error {
	cause, found := strings.CutPrefix(err.Error(), "user: lookup username "+name+": ")
	if !found {
		cause = "the name service failed"
	}
	return fmt.Errorf("look up the user: %s", cause)
}

func parseID(text string) (uint32, error) {
	id, err := strconv.ParseUint(text, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("the name service returned an invalid identifier: %w", err)
	}
	return uint32(id), nil
}
