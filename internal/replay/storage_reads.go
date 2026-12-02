package replay

import (
	"encoding/hex"
	"sort"
)

// StorageRead is a slot that execution actually requested from the historical
// provider. Provided means present in the fixture, not proven at a historical height.
type StorageRead struct {
	Address  string `json:"address"`
	Slot     string `json:"slot"`
	Provided bool   `json:"provided"`
}

// RecordingProvider wraps one offline replay, retaining MapProvider's other
// interfaces (including contract metadata). Reads satisfied by earlier
// transactions in the local state need no archive input and are not listed.
type RecordingProvider struct {
	*MapProvider
	reads map[[2]string]bool
}

func RecordInputs(p *MapProvider) *RecordingProvider {
	return &RecordingProvider{MapProvider: p, reads: make(map[[2]string]bool)}
}

func (p *RecordingProvider) Storage(addr []byte, slot [32]byte) ([32]byte, bool) {
	val, ok := p.MapProvider.Storage(addr, slot)
	p.reads[[2]string{hex.EncodeToString(addr), hex.EncodeToString(slot[:])}] = ok
	return val, ok
}

func (p *RecordingProvider) StorageReads() []StorageRead {
	out := make([]StorageRead, 0, len(p.reads))
	for key, ok := range p.reads {
		out = append(out, StorageRead{key[0], key[1], ok})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Address != out[j].Address {
			return out[i].Address < out[j].Address
		}
		return out[i].Slot < out[j].Slot
	})
	return out
}
