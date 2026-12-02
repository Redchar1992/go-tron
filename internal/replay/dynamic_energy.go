package replay

import (
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/resource"
)

// DynamicEnergyCheckpoint is raw contract/governance state at a known block
// boundary, not an estimate from receipts. An explicit all-zero ContractState
// records a known uninitialized contract; a missing contract is unknown.
type DynamicEnergyCheckpoint struct {
	Number    int64                                   `json:"number"`
	BlockID   string                                  `json:"blockID"`
	Params    *resource.DynamicEnergyParams           `json:"params"`
	Contracts map[string]resource.ContractEnergyState `json:"contracts"`
}

func (c *DynamicEnergyCheckpoint) Validate() error {
	if c.Params == nil || len(c.Contracts) == 0 {
		return fmt.Errorf("replay: dynamic energy checkpoint requires parameters and contract states")
	}
	if err := c.Params.Validate(); err != nil {
		return err
	}
	for key, s := range c.Contracts {
		b, err := hex.DecodeString(key)
		addr, addrErr := address.FromBytes(b)
		if err != nil || addrErr != nil || addr.Hex() != key {
			return fmt.Errorf("replay: invalid canonical dynamic-energy address %q", key)
		}
		if err := s.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// Protobuf-default zero is not evidence if an exporter simply omitted a field.
func (c *DynamicEnergyCheckpoint) UnmarshalJSON(data []byte) error {
	type checkpoint DynamicEnergyCheckpoint
	var v checkpoint
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	var raw struct {
		Params    map[string]*int64
		Contracts map[string]map[string]*int64
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	for _, k := range []string{"currentCycle", "threshold", "increaseFactor", "maxFactor"} {
		if raw.Params[k] == nil {
			return fmt.Errorf("replay: dynamic energy checkpoint missing parameter %s", k)
		}
	}
	for addr, st := range raw.Contracts {
		for _, k := range []string{"energyUsage", "energyFactor", "updateCycle"} {
			if st[k] == nil {
				return fmt.Errorf("replay: dynamic energy checkpoint missing %s for %s", k, addr)
			}
		}
	}
	*c = DynamicEnergyCheckpoint(v)
	return c.Validate()
}
