// Command issueproof compacts captured native issuance blocks into verifiable paths.
package main

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/merkle"
	"github.com/Redchar1992/go-tron/internal/replay"
)

type input struct {
	Block replay.BlockFixture
	Index int
}

func run() error {
	var rows []input
	if err := json.NewDecoder(os.Stdin).Decode(&rows); err != nil {
		return err
	}
	var paths [][]string
	for _, r := range rows {
		b, e := r.Block.Build()
		if e != nil {
			return e
		}
		if e = r.Block.Check(b); e != nil {
			return fmt.Errorf("issuance block %d: %w", r.Block.Number, e)
		}
		hashes := make([][]byte, len(b.Transactions))
		for i, tx := range b.Transactions {
			hashes[i], e = block.TxMerkleHash(tx)
			if e != nil {
				return e
			}
		}
		siblings, e := merkle.Proof(hashes, r.Index)
		if e != nil {
			return e
		}
		path := make([]string, 0, len(siblings))
		for _, h := range siblings {
			path = append(path, hex.EncodeToString(h))
		}
		paths = append(paths, path)
	}
	return json.NewEncoder(os.Stdout).Encode(paths)
}
func main() {
	if e := run(); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
