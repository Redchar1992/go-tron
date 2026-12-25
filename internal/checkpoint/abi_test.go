package checkpoint

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/db"
)

func TestCheckpointABIProjection(t *testing.T) {
	addr := append([]byte{0x41}, bytes.Repeat([]byte{0xdd}, 20)...)
	for _, tc := range []struct {
		name      string
		included  bool
		data      []byte
		wantError string
	}{
		{"observed_empty", true, []byte{}, ""},
		{"observed_nonempty", true, []byte{0x0a, 0}, ""},
		{"proved_absent", true, nil, "absent"},
		{"omitted", false, nil, "unknown checkpoint point abi:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := newReadSet(Anchor{})
			if tc.included {
				data.Points[rawKey("abi", addr)] = tc.data
			}
			wire, err := json.Marshal(data)
			if err != nil {
				t.Fatal(err)
			}
			var reopened readSet
			if err := json.Unmarshal(wire, &reopened); err != nil {
				t.Fatal(err)
			}
			s := &Snapshot{portable: true, data: &reopened}
			value, err := s.Get(append([]byte("abi/"), addr...))
			t.Logf("exists=%t empty=%t bytes=%x absent=%t fault=%t", err == nil,
				err == nil && len(value) == 0, value, errors.Is(err, db.ErrNotFound), s.Fault() != nil)
			switch tc.wantError {
			case "":
				if err != nil || value == nil || !bytes.Equal(value, tc.data) || s.Fault() != nil {
					t.Fatalf("present ABI row changed: %x %v", value, err)
				}
			case "absent":
				if !errors.Is(err, db.ErrNotFound) || s.Fault() != nil {
					t.Fatalf("observed absence changed: %v", err)
				}
			default:
				if err == nil || errors.Is(err, db.ErrNotFound) || !strings.Contains(err.Error(), tc.wantError) || s.Fault() == nil {
					t.Fatalf("missing observation passed as absence: %v", err)
				}
			}
		})
	}
}

func TestCheckpointABIInvalidAddress(t *testing.T) {
	s := &Snapshot{portable: true, data: newReadSet(Anchor{})}
	if _, err := s.Get(append([]byte("abi/\x42"), make([]byte, 20)...)); err == nil ||
		!strings.Contains(err.Error(), "invalid abi address") || s.Fault() == nil {
		t.Fatalf("wrong namespace prefix accepted: %v", err)
	}
}

func TestCheckpointABIMissingPhysicalTable(t *testing.T) {
	// Open only an empty directory; no LevelDB or read-set file is needed.
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	s := &Snapshot{t: tables{root: root, db: map[string]table{}}, data: newReadSet(Anchor{})}
	_, err = s.Get(append([]byte("abi/\x41"), make([]byte, 20)...))
	if err == nil || errors.Is(err, db.ErrNotFound) || !strings.Contains(err.Error(), `required java-tron store "abi"`) ||
		len(s.t.db) != 0 || s.Fault() == nil {
		t.Fatalf("missing table accepted as an absent row or opened a DB: %v", err)
	}
	t.Log("missing ABI table rejected before any database was opened")
}
