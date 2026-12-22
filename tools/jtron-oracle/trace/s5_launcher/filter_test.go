package main

import (
	"fmt"
	"testing"
)

// This is only a tiny model of the four instructions the candidate emits.
// No kernel, socket, process, or host restriction is ever exercised by it.
func interpretBPF(program []insn, arch, nr uint32, args [6]uint64) (uint32, error) {
	var a uint32
	for pc := 0; pc < len(program); pc++ {
		x := program[pc]
		switch x.code {
		case loadWord:
			switch x.k {
			case 0:
				a = nr
			case 4:
				a = arch
			default:
				if x.k < 16 || x.k > 60 || x.k%4 != 0 {
					return 0, fmt.Errorf("invalid load offset %d", x.k)
				}
				n := x.k - 16
				a = uint32(args[n/8] >> ((n % 8) * 8))
			}
		case jumpEQ:
			if a == x.k {
				pc += int(x.jt)
			} else {
				pc += int(x.jf)
			}
		case andWord:
			a &= x.k
		case retWord:
			return x.k, nil
		default:
			return 0, fmt.Errorf("unsupported model opcode %d", x.code)
		}
	}
	return 0, fmt.Errorf("no terminal return")
}

func TestWorkerFilterModel(t *testing.T) {
	s := specialCalls{execAt: 322, clone: 56, clone3: 435, prctl: 157, tgkill: 234, prlimit: 302,
		cloneFlags: 0x00110f00, cloneRequired: 0x10900, emptyPath: 0x1000,
		prctlAllowed: []uint32{21, 39, 15, 16}}
	// Deliberately just a minimal ordinary set in the model. The reviewed
	// Linux file lists its exact candidate runtime syscalls using x/sys.
	b := filter(s, []uint32{0, 1, 3, 257}, 14, 704)
	execArgs := func(fd, flag uint64) [6]uint64 { return [6]uint64{fd, 0, 0, 0, flag} }
	for _, v := range []struct {
		name string
		nr   uint32
		arg  [6]uint64
		want uint32
	}{
		{"read through filesystem policy", 0, [6]uint64{}, allow},
		{"ordinary open through filesystem policy", 257, [6]uint64{}, allow},
		{"pinned launch descriptor", s.execAt, execArgs(14, 0x1000), allow},
		{"wrong descriptor", s.execAt, execArgs(15, 0x1000), refuse},
		{"wrong exec flags", s.execAt, execArgs(14, 0), refuse},
		{"large descriptor bits", s.execAt, execArgs(1<<32|14, 0x1000), refuse},
		{"large flags bits", s.execAt, execArgs(14, 1<<32|0x1000), refuse},
		{"normal execve", 59, [6]uint64{}, refuse},
		{"vfork", 58, [6]uint64{}, refuse},
		{"fork", 57, [6]uint64{}, refuse},
		{"clone3 forces checked fallback", s.clone3, [6]uint64{}, noSys},
		{"JVM thread flags", s.clone, [6]uint64{0x10900}, allow},
		{"fork flags", s.clone, [6]uint64{17}, refuse},
		{"outside clone bits", s.clone, [6]uint64{0x10900 | 0x20000000}, refuse},
		{"high clone bits", s.clone, [6]uint64{1<<32 | 0x10900}, refuse},
		{"socket", 41, [6]uint64{}, refuse},
		{"socketpair", 53, [6]uint64{}, refuse},
		{"connect", 42, [6]uint64{}, refuse},
		{"sendmsg", 46, [6]uint64{}, refuse},
		{"io_uring", 425, [6]uint64{}, refuse},
		{"ptrace", 101, [6]uint64{}, refuse},
		{"open by handle", 304, [6]uint64{}, refuse},
		{"mount", 165, [6]uint64{}, refuse},
		{"general signal", 62, [6]uint64{}, refuse},
		{"same thread-group signal", s.tgkill, [6]uint64{704, 705, 3}, allow},
		{"other thread-group signal", s.tgkill, [6]uint64{703, 704, 3}, refuse},
		{"inspect no_new_privs", s.prctl, [6]uint64{39}, allow},
		{"arbitrary prctl", s.prctl, [6]uint64{24}, refuse},
		{"get limit", s.prlimit, [6]uint64{}, allow},
		{"change limit", s.prlimit, [6]uint64{0, 3, 0xabc}, refuse},
		{"x32 equivalent", 0x40000000 | 257, [6]uint64{}, refuse},
	} {
		t.Run(v.name, func(t *testing.T) {
			if got, err := interpretBPF(b, archX64, v.nr, v.arg); err != nil || got != v.want {
				t.Fatalf("got=%#x want=%#x err=%v", got, v.want, err)
			}
		})
	}
	if got, err := interpretBPF(b, 0x40000003, 0, [6]uint64{}); err != nil || got != kill {
		t.Fatalf("unexpected ABI did not fail closed: %#x %v", got, err)
	}
}
