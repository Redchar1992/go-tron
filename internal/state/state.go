package state

import (
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

var (
	accountPrefix  = []byte("a/")
	witnessPrefix  = []byte("w/")
	propertyPrefix = []byte("p/")
)

func nsKey(prefix, k []byte) []byte {
	out := make([]byte, 0, len(prefix)+len(k))
	out = append(out, prefix...)
	return append(out, k...)
}

var marshal = proto.MarshalOptions{Deterministic: true}

// State aggregates the chain stores over a single revocable database.
type State struct {
	DB             *db.Database
	Accounts       *AccountStore
	AssetIssues    *AssetIssueStore
	Witnesses      *WitnessStore
	Contracts      *ContractStore
	Storage        *StorageStore
	Properties     *PropertyStore
	Proposals      *ProposalStore
	Exchanges      *ExchangeStore
	Market         *MarketStore
	Delegated      *DelegatedResourceStore
	DelegatedIndex *DelegatedResourceIndexStore
	Votes          *VotesStore
	Delegation     *DelegationStore
	BlockLogs      *BlockLogStore
}

// New builds the store set over the given database.
func New(d *db.Database) *State {
	storage := &StorageStore{db: d}
	contracts := &ContractStore{db: d, onMetaChange: storage.invalidatePhysicalMeta}
	return &State{
		DB:             d,
		Accounts:       &AccountStore{d},
		AssetIssues:    &AssetIssueStore{d},
		Witnesses:      &WitnessStore{d},
		Contracts:      contracts,
		Storage:        storage,
		Properties:     &PropertyStore{d},
		Proposals:      &ProposalStore{d},
		Exchanges:      &ExchangeStore{d},
		Market:         &MarketStore{d},
		Delegated:      &DelegatedResourceStore{d},
		DelegatedIndex: &DelegatedResourceIndexStore{d},
		Votes:          &VotesStore{d},
		Delegation:     &DelegationStore{d},
		BlockLogs:      &BlockLogStore{d},
	}
}

// AccountStore persists core.Account keyed by 21-byte address.
type AccountStore struct{ db *db.Database }

// Put stores the account under its own Address.
func (s *AccountStore) Put(a *core.Account) error {
	b, err := marshal.Marshal(a)
	if err != nil {
		return err
	}
	return s.db.Put(nsKey(accountPrefix, a.GetAddress()), b)
}

// Get returns the account at addr, or db.ErrNotFound.
func (s *AccountStore) Get(addr []byte) (*core.Account, error) {
	return decodeAccount(s.db.Get(nsKey(accountPrefix, addr)))
}

// GetAtDepth reads a point in the current revocable block window.
func (s *AccountStore) GetAtDepth(addr []byte, depth int) (*core.Account, error) {
	return decodeAccount(s.db.GetAtDepth(nsKey(accountPrefix, addr), depth))
}

func decodeAccount(b []byte, err error) (*core.Account, error) {
	if err != nil {
		return nil, err
	}
	a := new(core.Account)
	if err := proto.Unmarshal(b, a); err != nil {
		return nil, err
	}
	return a, nil
}

// Has reports whether addr has an account.
func (s *AccountStore) Has(addr []byte) (bool, error) {
	return s.db.Has(nsKey(accountPrefix, addr))
}

// Delete removes the account at addr.
func (s *AccountStore) Delete(addr []byte) error {
	return s.db.Delete(nsKey(accountPrefix, addr))
}

// WitnessStore persists core.Witness keyed by 21-byte address.
type WitnessStore struct{ db *db.Database }

// Put stores the witness under its own Address.
func (s *WitnessStore) Put(w *core.Witness) error {
	b, err := marshal.Marshal(w)
	if err != nil {
		return err
	}
	return s.db.Put(nsKey(witnessPrefix, w.GetAddress()), b)
}

// Get returns the witness at addr, or db.ErrNotFound.
func (s *WitnessStore) Get(addr []byte) (*core.Witness, error) {
	b, err := s.db.Get(nsKey(witnessPrefix, addr))
	if err != nil {
		return nil, err
	}
	w := new(core.Witness)
	if err := proto.Unmarshal(b, w); err != nil {
		return nil, err
	}
	return w, nil
}

// Has reports whether addr has a witness.
func (s *WitnessStore) Has(addr []byte) (bool, error) {
	return s.db.Has(nsKey(witnessPrefix, addr))
}

// Each calls fn for every witness in deterministic key order — the maintenance-window Vi
// accumulation iterates all witnesses this way.
func (s *WitnessStore) Each(fn func(w *core.Witness) error) error {
	pairs, err := s.db.Scan(witnessPrefix)
	if err != nil {
		return err
	}
	for _, p := range pairs {
		w := new(core.Witness)
		if err := proto.Unmarshal(p.Value, w); err != nil {
			return err
		}
		if err := fn(w); err != nil {
			return err
		}
	}
	return nil
}
