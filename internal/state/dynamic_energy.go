package state

import (
	"fmt"

	"google.golang.org/protobuf/proto"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/resource"
)

// DynamicEnergy reads the on-chain gate separately from the parameters. A
// database bootstrapped before TIP-491 remains disabled, even on a new VM version.
func (s *PropertyStore) DynamicEnergy() (*resource.DynamicEnergyParams, error) {
	enabled, err := s.getOr([]byte("ALLOW_DYNAMIC_ENERGY"), 0)
	if err != nil || enabled == 0 {
		return nil, err
	}
	if enabled != 1 {
		return nil, fmt.Errorf("state: invalid ALLOW_DYNAMIC_ENERGY=%d", enabled)
	}
	p := new(resource.DynamicEnergyParams)
	for _, v := range []struct {
		key string
		out *int64
	}{
		{"CURRENT_CYCLE_NUMBER", &p.CurrentCycle},
		{"DYNAMIC_ENERGY_THRESHOLD", &p.Threshold},
		{"DYNAMIC_ENERGY_INCREASE_FACTOR", &p.IncreaseFactor},
		{"DYNAMIC_ENERGY_MAX_FACTOR", &p.MaxFactor},
	} {
		n, ok, err := s.GetInt64([]byte(v.key))
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("state: missing %s with dynamic energy enabled", v.key)
		}
		*v.out = n
	}
	return p, p.Validate()
}

// SaveDynamicEnergy initializes the globals from a checkpoint. The live cycle
// is subsequently advanced by the ordinary DPoS maintenance path.
func (s *PropertyStore) SaveDynamicEnergy(p resource.DynamicEnergyParams) error {
	if err := p.Validate(); err != nil {
		return err
	}
	for _, v := range []struct {
		key   string
		value int64
	}{
		{"CURRENT_CYCLE_NUMBER", p.CurrentCycle},
		{"DYNAMIC_ENERGY_THRESHOLD", p.Threshold},
		{"DYNAMIC_ENERGY_INCREASE_FACTOR", p.IncreaseFactor},
		{"DYNAMIC_ENERGY_MAX_FACTOR", p.MaxFactor},
		{"ALLOW_DYNAMIC_ENERGY", 1},
	} {
		if err := s.PutInt64([]byte(v.key), v.value); err != nil {
			return err
		}
	}
	return nil
}

var contractEnergyPrefix = []byte("ce/")

func (s *ContractStore) GetEnergyState(addr []byte) (resource.ContractEnergyState, error) {
	var out resource.ContractEnergyState
	b, err := s.db.Get(nsKey(contractEnergyPrefix, addr))
	if err != nil {
		return out, err
	}
	var state core.ContractState
	if err := proto.Unmarshal(b, &state); err != nil {
		return out, err
	}
	out = resource.ContractEnergyState{EnergyUsage: state.EnergyUsage, EnergyFactor: state.EnergyFactor, UpdateCycle: state.UpdateCycle}
	return out, out.Validate()
}

func (s *ContractStore) PutEnergyState(addr []byte, st resource.ContractEnergyState) error {
	if err := st.Validate(); err != nil {
		return err
	}
	b, err := marshal.Marshal(&core.ContractState{EnergyUsage: st.EnergyUsage, EnergyFactor: st.EnergyFactor, UpdateCycle: st.UpdateCycle})
	if err != nil {
		return err
	}
	return s.db.Put(nsKey(contractEnergyPrefix, addr), b)
}
