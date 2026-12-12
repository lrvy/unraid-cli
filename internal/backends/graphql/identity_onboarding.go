package graphql

import (
	"context"
	"encoding/json"
	"github.com/lrvy/unraid-cli/internal/adapters"
)

type onboarding struct {
	Completed *bool  `json:"completed"`
	Version   string `json:"completedAtVersion"`
	Status    string `json:"status"`
}

func (g *GraphQLBackend) onboarding(ctx context.Context) (onboarding, error) {
	var data struct {
		Customization struct {
			State onboarding `json:"onboarding"`
		} `json:"customization"`
	}
	if g.key == "" {
		return onboarding{}, unavailable
	}
	_, err := g.query(ctx, "query AgentOnboarding { customization { onboarding { completed completedAtVersion status } } }", &data)
	if err != nil || data.Customization.State.Completed == nil {
		return onboarding{}, unavailable
	}
	return data.Customization.State, nil
}
func (g *GraphQLBackend) OnboardingVersion(ctx context.Context, identity adapters.Identity) (string, error) {
	local, err := identity.OnboardingState(ctx)
	if err != nil || local.Completed {
		return "", unavailable
	}
	o, err := g.onboarding(ctx)
	if err != nil || *o.Completed || o.Status != "INCOMPLETE" {
		return "", unavailable
	}
	b, _ := json.Marshal(local)
	return g.identityBinding(b), nil
}
func (g *GraphQLBackend) CompleteOnboarding(ctx context.Context, identity adapters.Identity) (adapters.Reference, error) {
	if adapters.CheckIdentityGrant(ctx, onboardingComplete, []string{"host"}) != nil {
		return adapters.Reference{}, adapters.ErrNotApplied
	}
	if _, err := g.OnboardingVersion(ctx, identity); err != nil {
		return adapters.Reference{}, adapters.ErrNotApplied
	}
	var data struct {
		Onboarding struct {
			State onboarding `json:"completeOnboarding"`
		} `json:"onboarding"`
	}
	_, err := g.query(ctx, "mutation AgentCompleteOnboarding { onboarding { completeOnboarding { completed completedAtVersion status } } }", &data)
	if err != nil || data.Onboarding.State.Completed == nil || !*data.Onboarding.State.Completed {
		return adapters.Reference{}, unavailable
	}
	local, err := identity.OnboardingState(ctx)
	if err != nil || !local.Completed || local.ForceOpen || local.CompletedAtVersion != local.OSVersion {
		return adapters.Reference{}, unavailable
	}
	o, err := g.onboarding(ctx)
	if err != nil || !*o.Completed || o.Status != "COMPLETED" || o.Version != local.OSVersion {
		return adapters.Reference{}, unavailable
	}
	return adapters.Reference{Ref: "onboarding:completed:" + local.OSVersion}, nil
}
