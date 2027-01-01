package main

import (
	"context"
	"flag"
	"fmt"
	"sync"

	"github.com/joyautomation/cuttle/internal/gate"
	"github.com/joyautomation/cuttle/internal/links"
)

func addLinkBroker(fs *flag.FlagSet) *string {
	return fs.String("link-broker", "", "the MQTT broker on this machine that the units that run here read each other's tags over (tcp://127.0.0.1:<port>), without a password. Every unit then publishes ALL its tags there, and any program on this machine can read them, and can publish as a unit. Without it, links are cut off. It needs "+links.NautNeeded()+". On the builder, agents and cards go by this flag and naut of the builder's own machine: an instance that follows has its own, and its own page says so when its links are off")
}

// linkBroker is where the units' links go, and whether naut is too old for them. That is no reason
// not to start: after a power cut the units have to come up. Their links are cut off then.
func linkBroker(ctx context.Context, given, naut string) (broker string, oldNaut bool, err error) {
	if given == "" {
		return "", false, nil
	}
	if broker, err = links.ParseBroker(given); err != nil {
		return "", false, fmt.Errorf("--link-broker: %w", err)
	}
	ver, _ := nautVersion(ctx, naut) // one that doesn't say it is told by its commit, or not at all
	if !links.NautFits(naut, ver) {
		return "", true, nil
	}
	return broker, false, nil
}

// linksFit is serve.NautHost.LinksFit, where checked is the file that linkBroker looked at: a unit can be
// started from another one (nautWatch.pick), and that one's word is kept until it is another again.
func linksFit(checked string) func(context.Context, string) bool {
	var mu sync.Mutex
	file, seen, fits := checked, gate.See(checked), true
	return func(ctx context.Context, path string) bool {
		now := gate.See(path)
		mu.Lock()
		if path == file && seen.Same(now) {
			defer mu.Unlock()
			return fits
		}
		mu.Unlock()
		ver, err := nautVersion(ctx, path)
		if err != nil {
			return false // asked again at the next start
		}
		is := links.NautFits(path, ver)
		mu.Lock()
		defer mu.Unlock()
		file, seen, fits = path, now, is
		return is
	}
}

// whyLinksOff is why no link gives a value here, for the builder's cards; "" when they do.
func whyLinksOff(broker string, oldNaut bool) string {
	switch {
	case oldNaut:
		return "links need " + links.NautNeeded() + ", and the one here is older or doesn't say what it is"
	case broker == "":
		return "Cuttle runs without --link-broker, which needs " + links.NautNeeded()
	}
	return ""
}

const oldNautForLinks = "WARNING: the links between units are cut off: --link-broker needs %s, and this one is older or doesn't say what it is. The units run; what one reads of another is marked as not connected"
