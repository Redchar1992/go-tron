package tvm

import "github.com/holiman/uint256"

// Each execution frame owns only the slots it wrote. Lookups walk at most
// the TVM call depth; even an explicit zero shadows an ancestor. Neither
// keys nor values are routed through persistent storage or its preimages.
type transientSlot struct {
	address uint256.Int
	key     uint256.Int
}

type transientFrame struct {
	parent *transientFrame
	writes map[transientSlot]uint256.Int
}

func (f *transientFrame) store(k transientSlot, v uint256.Int) {
	if f.writes == nil {
		f.writes = make(map[transientSlot]uint256.Int)
	}
	f.writes[k] = v
}

// Like RepositoryImpl.commitTransientStorage, merge only successful
// children into their immediate parent. A later parent rollback discards
// the merged slots along with its own. The root has no commit target.
func (f *transientFrame) commit() {
	if f.parent != nil {
		for k, v := range f.writes {
			f.parent.store(k, v)
		}
	}
}

func opTload(in *interpreter, sc *scope) error {
	word := sc.stack.peek(0)
	k := transientSlot{addrWord(sc.contract.Self), *word}
	for f := in.transient; f != nil; f = f.parent {
		if v, ok := f.writes[k]; ok {
			*word = v
			return nil
		}
	}
	word.Clear()
	return nil
}

func opTstore(in *interpreter, sc *scope) error {
	if in.readOnly {
		return ErrStaticStateChange
	}
	key, _ := sc.stack.pop()
	value, _ := sc.stack.pop()
	in.transient.store(transientSlot{addrWord(sc.contract.Self), key}, value)
	return nil
}
