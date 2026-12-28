package store

import (
	"errors"
	"slices"
	"strings"
)

// RevertList is what a request takes out: the ids of the requests that it reverts, newest first
// on main, with one space between two. It is "" on a request that is no revert.
//
// It is one text and not a list in the file, so that a Cuttle from before it could have more than
// one id can't do a part of such a revert: that one finds no request of this name. The text is
// kept as it was read, whatever it is. Only IDs says what to take out.
type RevertList string

// Reverts is the list with these ids, newest first.
func Reverts(ids ...string) RevertList { return RevertList(strings.Join(ids, " ")) }

// ErrRevertList: the text isn't such a list, so nobody knows what the request is to take out.
var ErrRevertList = errors.New("store: bad list of requests to revert")

// IDs are the ids, all of them or an error, never a part. That they are newest first can't be
// seen here: only main has the order.
func (l RevertList) IDs() ([]string, error) {
	ids := l.Words()
	if len(ids) == 0 {
		return nil, ErrRevertList
	}
	for i, id := range ids {
		if !ValidID(id) || slices.Contains(ids[:i], id) {
			return nil, ErrRevertList
		}
	}
	return ids, nil
}

// Names says whether id is in the text. Unlike IDs it never fails: it is for looking for the
// reverts of one request, and never for making one.
func (l RevertList) Names(id string) bool { return id != "" && slices.Contains(l.Words(), id) }

// Words are the parts of the text, whatever they are, none for "". As with Names, nothing may be
// taken out by them.
func (l RevertList) Words() []string {
	if l == "" {
		return nil
	}
	return strings.Split(string(l), " ")
}
