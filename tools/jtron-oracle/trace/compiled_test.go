package trace

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// Inspect the actual Gradle outputs, not a copy of BlockTrace compiled by
// the wire control. This neither loads node classes nor attests to a JAR.
func TestCompiledV37Trace(t *testing.T) {
	root, ok := os.LookupEnv("GOTRON_TRACE_V37_BUILD")
	if !ok {
		t.Skip("set GOTRON_TRACE_V37_BUILD to the patched v37 build checkout")
	}
	if !filepath.IsAbs(root) {
		t.Fatal("GOTRON_TRACE_V37_BUILD must be an absolute path")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	disassemble := func(module, class string) string {
		t.Helper()
		file := filepath.Join(root, module, "build/classes/java/main/org/tron/core", class+".class")
		cmd := exec.CommandContext(ctx, "javap", "-J-Xmx128m", "-J-XX:ActiveProcessorCount=2",
			"-J-Duser.language=en", "-p", "-s", "-c", file)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("javap %s: %v", file, err)
		}
		code := strings.ReplaceAll(string(out), "\r\n", "\n")
		name := "org.tron.core." + strings.ReplaceAll(class, "/", ".")
		if !strings.Contains(code, "class "+name+" ") {
			t.Fatalf("expected %s in %s", name, file)
		}
		return code
	}

	// A stale writer can have the same method names but incompatible JVM
	// descriptors. Check the target of every call, including private lambdas.
	writerCode := disassemble("chainbase", "db/BlockTrace")
	disassemble("chainbase", "db/BlockTrace$Change")
	method := regexp.MustCompile(`(?m)^  public static \w+ (\w+)\(.*\);\n +descriptor: (\S+)`)
	signatures := make(map[string]string)
	for _, m := range method.FindAllStringSubmatch(writerCode, -1) {
		signatures[m[1]] = m[2]
	}
	call := regexp.MustCompile(`\binvokestatic\s+#\d+\s+// Method org/tron/core/db/BlockTrace\.(\w+):(\S+)`)
	for _, tc := range []struct{ module, class, want string }{
		{"chainbase", "db/TransactionTrace", "energy"},
		{"chainbase", "db/BandwidthProcessor", "sponsor"},
		{"actuator", "actuator/VMActuator", "committed committed"},
		{"actuator", "vm/repository/RepositoryImpl", "scanned"},
		{"actuator", "vm/program/Storage", "inTransaction invalidStorage visitStore write"},
		{"framework", "db/Manager", "abort active begin finish publish retry startTx"},
	} {
		code := disassemble(tc.module, tc.class)
		if tc.class == "db/Manager" {
			for _, pin := range []string{Target, HookSHA256()} {
				if !strings.Contains(code, "// String "+pin+"\n") {
					t.Fatalf("compiled Manager missing trace pin %s", pin)
				}
			}
		}
		var calls []string
		for _, m := range call.FindAllStringSubmatch(code, -1) {
			if signatures[m[1]] != m[2] {
				t.Fatalf("%s calls BlockTrace.%s:%s, writer has %q", tc.class, m[1], m[2], signatures[m[1]])
			}
			calls = append(calls, m[1])
		}
		slices.Sort(calls)
		if strings.Join(calls, " ") != tc.want {
			t.Fatalf("%s BlockTrace calls: got %v, want %s", tc.class, calls, tc.want)
		}
		t.Logf("%s: %v", tc.class, calls)
	}
}
