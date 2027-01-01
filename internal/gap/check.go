package gap

import "time"

// Input is everything a check may look at.
type Input struct {
	Design   *Design
	Captures *Captures
	Results  *Results
	At       time.Time
	MaxAge   MaxAges
	// UnitTrees are the git tree ids of the design's cuttle units (by unit name), computed by
	// the caller from the committed design (docs/GAP-REPORT.md 3a). A unit with no entry has no
	// design tree, and the applied-tree check can never pass for it.
	UnitTrees map[string]UnitTree
}

// UnitTree is the design-side tree id of one cuttle unit, or the reason the caller has none.
type UnitTree struct {
	ID      string
	Problem string
}

// MaxAges are the maximum evidence ages. Zero values mean the defaults.
type MaxAges struct {
	Results          time.Duration
	RedfishInventory time.Duration
	RunningConfig    time.Duration
	NautCheck        time.Duration
	LogixDiff        time.Duration
	CuttleInstance   time.Duration
	IncusInventory   time.Duration
	KubeInventory    time.Duration
	PortLook         time.Duration
}

// overlay returns m with its zero fields taken from def.
func (m MaxAges) overlay(def MaxAges) MaxAges {
	if m.Results == 0 {
		m.Results = def.Results
	}
	if m.RedfishInventory == 0 {
		m.RedfishInventory = def.RedfishInventory
	}
	if m.RunningConfig == 0 {
		m.RunningConfig = def.RunningConfig
	}
	if m.NautCheck == 0 {
		m.NautCheck = def.NautCheck
	}
	if m.LogixDiff == 0 {
		m.LogixDiff = def.LogixDiff
	}
	if m.CuttleInstance == 0 {
		m.CuttleInstance = def.CuttleInstance
	}
	if m.IncusInventory == 0 {
		m.IncusInventory = def.IncusInventory
	}
	if m.KubeInventory == 0 {
		m.KubeInventory = def.KubeInventory
	}
	if m.PortLook == 0 {
		m.PortLook = def.PortLook
	}
	return m
}

// Default maximum ages (GAP-REPORT.md section 5).
const DefaultResultsMaxAge = 7 * 24 * time.Hour

// DefaultRedfishMaxAge and DefaultRunningConfigMaxAge are the other defaults (section 5).
const (
	DefaultRedfishMaxAge        = 7 * 24 * time.Hour
	DefaultRunningConfigMaxAge  = 24 * time.Hour
	DefaultNautCheckMaxAge      = 24 * time.Hour
	DefaultLogixDiffMaxAge      = 24 * time.Hour
	DefaultCuttleInstanceMaxAge = 24 * time.Hour
	DefaultIncusMaxAge          = 24 * time.Hour
	DefaultKubeMaxAge           = 24 * time.Hour
	DefaultPortLookMaxAge       = 7 * 24 * time.Hour
)

func (m MaxAges) portLook() time.Duration {
	if m.PortLook > 0 {
		return m.PortLook
	}
	return DefaultPortLookMaxAge
}

func (m MaxAges) incus() time.Duration {
	if m.IncusInventory > 0 {
		return m.IncusInventory
	}
	return DefaultIncusMaxAge
}

func (m MaxAges) kube() time.Duration {
	if m.KubeInventory > 0 {
		return m.KubeInventory
	}
	return DefaultKubeMaxAge
}

func (m MaxAges) nautCheck() time.Duration {
	if m.NautCheck > 0 {
		return m.NautCheck
	}
	return DefaultNautCheckMaxAge
}

func (m MaxAges) logixDiff() time.Duration {
	if m.LogixDiff > 0 {
		return m.LogixDiff
	}
	return DefaultLogixDiffMaxAge
}

func (m MaxAges) runningConfig() time.Duration {
	if m.RunningConfig > 0 {
		return m.RunningConfig
	}
	return DefaultRunningConfigMaxAge
}

func (m MaxAges) redfish() time.Duration {
	if m.RedfishInventory > 0 {
		return m.RedfishInventory
	}
	return DefaultRedfishMaxAge
}

func (m MaxAges) results() time.Duration {
	if m.Results > 0 {
		return m.Results
	}
	return DefaultResultsMaxAge
}

// Check is a pure function from the inputs to findings. A check binds to a capture kind
// (never to a collector); CaptureKind is "" for checks that read results instead.
type Check interface {
	Layer() string
	CaptureKind() string
	Run(in *Input) []Finding
}

// Registry is the ordered list of checks. BMC and switch checks register here later.
var Registry = []Check{baselineCheck{}, bmcCheck{}, switchCheck{}, plcCheck{}, incusCheck{}, kubeCheck{}, cableCheck{}}

func freshness(at, evidence time.Time, max time.Duration) string {
	if at.Sub(evidence) < max {
		return Fresh
	}
	return Stale
}

func (m MaxAges) cuttleInstance() time.Duration {
	if m.CuttleInstance > 0 {
		return m.CuttleInstance
	}
	return DefaultCuttleInstanceMaxAge
}
