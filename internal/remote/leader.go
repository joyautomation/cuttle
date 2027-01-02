package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/joyautomation/reef/internal/goahead"
)

// Leader is the instance that builds, by the newest signed go-ahead that the repo of this instance has saved, "" when
// it has none. It goes before the role in system.yaml, which a promote doesn't change: nobody may be left to approve
// that.
func Leader(ctx context.Context, store GoStore) (string, error) {
	r, err := Saved(ctx, store)
	return r.Builder, err
}

// Saved is that go-ahead, zero for none. What is saved there was made here, or verified before (settle, follow.Promote).
// The git server isn't asked.
func Saved(ctx context.Context, store GoStore) (x goahead.Record, err error) {
	x, _, err = Landed(ctx, store)
	return x, err
}

// Landed is Saved. mine: it was made here, and isn't that of a builder that took over.
func Landed(ctx context.Context, store GoStore) (x goahead.Record, mine bool, err error) {
	refs, err := store.GoRefs(ctx)
	if err != nil {
		return x, false, err
	}
	oid := refs["replaced-by"]
	if oid == "" {
		oid, mine = refs["go"], true
	}
	if oid == "" {
		return x, false, nil
	}
	data, _, err := store.ReadGoAhead(ctx, oid)
	if err == nil {
		err = json.Unmarshal(data, &x)
	}
	if err == nil && x.Builder == "" {
		err = errors.New("it names no builder")
	}
	if err != nil {
		return goahead.Record{}, false, fmt.Errorf("the go-ahead saved in the system repo can't be read, so nobody can say which instance builds: %w", err)
	}
	return x, mine, nil
}
