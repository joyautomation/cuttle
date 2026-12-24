package builder

import (
	"context"
	"reflect"
	"testing"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
)

var twinGone = contract.TwinNote{Text: "gone", Naut: "panic"}

// endingTwins is fakeTwins that keeps each start's Ended, and can end a unit
// before Start returns.
type endingTwins struct {
	*fakeTwins
	ended []func(string, contract.TwinNote)
	early bool
}

func (t *endingTwins) Start(ctx context.Context, s contract.TwinSpec) ([]contract.TwinLink, error) {
	t.ended = append(t.ended, s.Ended)
	if t.early {
		s.Ended("lift", twinGone)
	}
	return []contract.TwinLink{{Unit: "lift", URL: "http://lift"}, {Unit: "press", URL: "http://press"}}, nil
}

func endingSetup(t *testing.T, early bool) (*env, *Service, *endingTwins, string) {
	t.Helper()
	e, s := svcSetup(t, editLift)
	tw := &endingTwins{fakeTwins: e.twins, early: early}
	e.b.Twins = tw
	id := e.create("x", "lift")
	e.step()
	e.want(id, store.Review)
	return e, s, tw, id
}

func gone(t *testing.T, e *env, id string) {
	t.Helper()
	l := e.b.TwinLinks(id)
	want := []contract.TwinLink{{Unit: "lift", Notes: []contract.TwinNote{twinGone}}, {Unit: "press", URL: "http://press"}}
	if !reflect.DeepEqual(l, want) {
		t.Errorf("%+v", l)
	}
}

// A unit whose naut ends loses its link, says why, and an open card is told.
func TestATwinThatEndsIsOnTheCard(t *testing.T) {
	e, s, tw, id := endingSetup(t, false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream, err := s.Subscribe(ctx, front, "")
	if err != nil {
		t.Fatal(err)
	}
	before := e.b.TwinLinks(id)
	tw.ended[0]("lift", twinGone)
	gone(t, e, id)
	if before[0].URL == "" {
		t.Error("the links a caller held were changed")
	}
	r := e.want(id, store.Review)
	select {
	case ev := <-stream:
		want := api.StateEvent{ID: id, State: store.Review, Round: latestN(r)}
		if ev.Name != api.EventState || ev.Unit != "lift" || ev.State == nil || *ev.State != want {
			t.Errorf("%+v", ev)
		}
	default:
		t.Error("no event")
	}
}

// One that ends while its twin's other units still start is kept.
func TestATwinThatEndsAsItStarts(t *testing.T) {
	e, _, _, id := endingSetup(t, true)
	gone(t, e, id)
}

// An end of a twin that is gone or replaced changes nothing.
func TestTheEndOfAnEarlierTwin(t *testing.T) {
	e, _, tw, id := endingSetup(t, false)
	e.b.stopTwin(id)
	tw.ended[0]("lift", twinGone)
	if l := e.b.TwinLinks(id); len(l) != 0 {
		t.Errorf("after the stop: %+v", l)
	}
	e.b.startTwin(context.Background(), e.want(id, store.Review), contract.TwinSpec{RequestID: id, Units: []string{"lift", "press"}})
	tw.ended[0]("lift", twinGone)
	if l := e.b.TwinLinks(id); len(l) != 2 || l[0].URL == "" {
		t.Errorf("the next twin: %+v", l)
	}
}
