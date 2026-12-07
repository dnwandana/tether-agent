package security

import "sync"

// Policy holds the settings that the gate reads on each decision. This copy lets a bench
// file that sets the policy build on the before side of the compare. It stores the fields
// through the old setters.
type Policy struct {
	HumanOnly      []string
	ProtectedPaths []string
	BoundSecrets   []string
}

var (
	basePolicyMu sync.Mutex
	basePolicy   Policy
)

// SetPolicy replaces the whole policy.
func SetPolicy(p Policy) {
	basePolicyMu.Lock()
	defer basePolicyMu.Unlock()
	basePolicy = Policy{
		HumanOnly:      append([]string(nil), p.HumanOnly...),
		ProtectedPaths: append([]string(nil), p.ProtectedPaths...),
		BoundSecrets:   append([]string(nil), p.BoundSecrets...),
	}
	SetHumanOnlyRules(basePolicy.HumanOnly)
	AddProtectedPathPatterns(basePolicy.ProtectedPaths)
	SetBoundSecretNames(basePolicy.BoundSecrets)
}

// UpdatePolicy calls fn on a copy of the current policy and stores the result.
func UpdatePolicy(fn func(*Policy)) {
	basePolicyMu.Lock()
	p := basePolicy
	basePolicyMu.Unlock()
	fn(&p)
	SetPolicy(p)
}

// ResetPolicy clears the policy.
func ResetPolicy() { SetPolicy(Policy{}) }
