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
// that. What is saved there was made here, or verified before (settle, follow.Promote). The git server isn't asked.
func Leader(ctx context.Context, store GoStore) (string, error) {
	refs, err := store.GoRefs(ctx)
	if err != nil {
		return "", err
	}
	oid := refs["replaced-by"]
	if oid == "" {
		oid = refs["go"]
	}
	if oid == "" {
		return "", nil
	}
	data, _, err := store.ReadGoAhead(ctx, oid)
	var x goahead.Record
	if err == nil {
		err = json.Unmarshal(data, &x)
	}
	if err == nil && x.Builder == "" {
		err = errors.New("it names no builder")
	}
	if err != nil {
		return "", fmt.Errorf("the go-ahead saved in the system repo can't be read, so nobody can say which instance builds: %w", err)
	}
	return x.Builder, nil
}
