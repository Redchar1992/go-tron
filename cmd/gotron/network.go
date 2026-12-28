package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/p2p"
)

func checkNetworkFlags(fs *flag.FlagSet, check bool, path string) error {
	if !check || path == "" || fs.NArg() != 0 {
		return fmt.Errorf("usage: gotron --check-network -c PROFILE [--peer-hello MESSAGE]")
	}
	var err error
	fs.Visit(func(f *flag.Flag) {
		if f.Name != "c" && f.Name != "check-network" && f.Name != "peer-hello" {
			err = fmt.Errorf("--check-network cannot be combined with --%s", f.Name)
		}
	})
	return err
}

func checkNetworkFile(path, hello string, out io.Writer) error {
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	id, err := cfg.NetworkIdentity()
	if err != nil {
		return err
	}
	if id == nil {
		return fmt.Errorf("--check-network requires an explicit network profile")
	}
	report := struct {
		Scope      string           `json:"scope"`
		Identity   *config.Identity `json:"identity"`
		PeerClaims *p2p.PeerChain   `json:"peerClaims,omitempty"`
		Ready      bool             `json:"ready"`
	}{Scope: "offline-network-identity", Identity: id}
	if hello != "" {
		f, err := os.Open(hello)
		if err != nil {
			return err
		}
		defer f.Close()
		message, err := io.ReadAll(io.LimitReader(f, p2p.NileHelloLimit+1))
		if err != nil {
			return err
		}
		syncNet, err := p2p.SyncNetworkForIdentity(id)
		if err != nil {
			return err
		}
		report.PeerClaims, err = p2p.InspectPeerHello(message, syncNet)
		if err != nil {
			return err
		}
	}
	return json.NewEncoder(out).Encode(report)
}
