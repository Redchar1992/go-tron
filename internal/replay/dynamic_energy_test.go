package replay

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDynamicEnergyCheckpointUnknownIsNotZero(t *testing.T) {
	const valid = `{"number":5,"blockID":"abc","params":{"currentCycle":10,"threshold":0,"increaseFactor":0,"maxFactor":0},"contracts":{"410000000000000000000000000000000000000001":{"energyUsage":0,"energyFactor":0,"updateCycle":0}}}`
	for _, test := range []struct {
		key, repl string
		ok        bool
	}{
		{"nothing", "", true}, {`"energyFactor":0,`, "", false}, {`"energyUsage":0`, `"energyUsage":null`, false},
		{`"threshold":0,`, "", false}, {`"maxFactor":0`, `"maxFactor":100001`, false}, {`"4100`, `"4200`, false},
	} {
		var c DynamicEnergyCheckpoint
		err := json.Unmarshal([]byte(strings.Replace(valid, test.key, test.repl, 1)), &c)
		if (err == nil) != test.ok {
			t.Fatalf("%s: %v", test.key, err)
		}
	}
}
