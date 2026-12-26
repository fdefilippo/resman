package authcheck

import (
	"errors"
	"fmt"
	"os/user"
	"strconv"
)

// ErrUnknown means that the name service answered and has no such entry. Any
// other GroupResolver error means that it could not answer.
var ErrUnknown = errors.New("unknown to the name service")

// GroupResolver reads accounts and groups from the name service.
type GroupResolver interface {
	UserID(username string) (uint32, error)
	// GroupIDs returns every group of a user, the primary one included.
	GroupIDs(username string) ([]uint32, error)
	GroupID(group string) (uint32, error)
}

// systemGroups uses NSS through os/user, which needs cgo. The PAM binding does
// too, so no build of this package can silently read only /etc/group.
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

func (systemGroups) GroupIDs(username string) ([]uint32, error) {
	account, err := lookupUser(username)
	if err != nil {
		return nil, err
	}
	texts, err := account.GroupIds()
	if err != nil {
		return nil, fmt.Errorf("list the groups of user %q: %w", username, err)
	}
	gids := make([]uint32, 0, len(texts)+1)
	for _, text := range append(texts, account.Gid) {
		gid, err := parseID(text)
		if err != nil {
			return nil, err
		}
		gids = append(gids, gid)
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
		return nil, fmt.Errorf("user %q is %w", name, ErrUnknown)
	}
	if err != nil {
		return nil, fmt.Errorf("look up user %q: %w", name, err)
	}
	return account, nil
}

func parseID(text string) (uint32, error) {
	id, err := strconv.ParseUint(text, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("the name service returned an invalid identifier: %w", err)
	}
	return uint32(id), nil
}
