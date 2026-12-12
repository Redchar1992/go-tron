package vmoracle

// Controlled native tables; no outcomes, receipts or Go-selected resource lanes.
type DelegationInput struct {
	ParentMS int64             `json:"parentMS"`
	Signed   []string          `json:"signed"`
	Stocks   []DelegationStock `json:"stocks"`
}
type DelegationStock struct {
	EnergyPayer  string            `json:"energyPayer,omitempty"`
	ChargeMS     int64             `json:"chargeMS,omitempty"`
	ChargeEnergy int64             `json:"chargeEnergy,omitempty"`
	Name         string            `json:"name"`
	Accounts     map[string]string `json:"accounts"`
	Resources    map[string]string `json:"resources"`
	Edges        map[string]string `json:"edges"`
	NetLimit     int64             `json:"netLimit"`
	NetWeight    int64             `json:"netWeight"`
	EnergyLimit  int64             `json:"energyLimit"`
	EnergyWeight int64             `json:"energyWeight"`
	Delay        int64             `json:"delay"`
	Cancel       int64             `json:"cancel"`
	DR           int64             `json:"dr"`
	MaxLock      int64             `json:"maxLock"`
}
