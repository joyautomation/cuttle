package mcpserver

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
)

type noArgs struct{}

// systemView is get_system's answer: Cuttle's own facts. Unit and runner
// names match Cuttle's own pattern (lowercase letters, digits, dashes), so
// they carry no words. Left out of api.InstanceStatus: a unit's port and URL
// (the way to its own listener), the text of an apply's error, and what a
// runner says of itself (agent, model, version, why it is blocked, budget).
type systemView struct {
	Instance string       `json:"instance"`
	Units    []api.UnitV1 `json:"units"`
	Runners  []runnerView `json:"runners"`
	// Truncated: there are more units or runners than fit.
	Truncated bool `json:"truncated,omitempty"`
}

type runnerView struct {
	Name      string           `json:"name"`
	Auth      string           `json:"auth"`
	Connected bool             `json:"connected"`
	Blocked   bool             `json:"blocked"`
	WorkingOn *api.RunnerLease `json:"working_on,omitempty"`
}

func (s *Server) addSystem(m *mcp.Server) {
	add(s, m, &mcp.Tool{
		Name: "get_system",
		Description: "The state of this Cuttle system: each unit (one Nautilus controller) with its health, the commit it runs and how its last apply went; " +
			"and the runners that work requests, with what each is working on.",
		Annotations: readOnly("Get the system's state"),
	}, authz.Instance, func(ctx context.Context, c api.Caller, _ noArgs) (systemView, error) {
		st, err := s.cuttle.Instance(ctx, c)
		if err != nil {
			return systemView{}, err
		}
		v := systemView{Instance: st.Instance}
		var runners []runnerView
		for _, r := range st.Runners {
			runners = append(runners, runnerView{Name: r.Name, Auth: r.Auth, Connected: r.Polling || r.Lease != nil,
				Blocked: r.Blocked != "", WorkingOn: r.Lease})
		}
		rm := roomIn(v)
		v.Units, v.Runners = keep(rm, api.UnitsV1(st.Units)), keep(rm, runners)
		v.Truncated = rm.cut
		return v, nil
	})
}
