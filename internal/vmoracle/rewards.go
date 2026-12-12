package vmoracle

// RewardInput contains only opening stocks and policy. No Go-computed
// recipients, balances, child witness capsules or solid heights are sent.
type RewardInput struct {
	Block       string            `json:"block"`
	Active      string            `json:"active"`
	ParentMS    int64             `json:"parentMS"`
	Solid       int64             `json:"solid"`
	Cycle       int64             `json:"cycle"`
	Optimized   bool              `json:"optimized"`
	Delegated   bool              `json:"delegated"`
	ProducerSun int64             `json:"producerSun"`
	StandbySun  int64             `json:"standbySun"`
	Ring        string            `json:"ring"`
	Index       int64             `json:"index"`
	Rows        []RewardCandidate `json:"rows"`
}

type RewardCandidate struct {
	Witness   string `json:"witness"`
	Allowance int64  `json:"allowance"`
	Pool      int64  `json:"pool"`
	Brokerage *int   `json:"brokerage,omitempty"`
}
