package main

// Small classic-BPF encoder, split from syscall installation so the exact
// branches can be exercised on a non-Linux host without a sandbox syscall.
// Offsets are for Linux seccomp_data on amd64.
type insn struct {
	code   uint16
	jt, jf uint8
	k      uint32
}

const (
	loadWord = 0x20
	jumpEQ   = 0x15
	andWord  = 0x54
	retWord  = 0x06
	archX64  = 0xc000003e
	allow    = 0x7fff0000
	refuse   = 0x00050001 // errno EPERM
	noSys    = 0x00050026 // Linux ENOSYS (clone3 fallback only)
	kill     = 0x80000000
)

type specialCalls struct {
	execAt, clone, clone3, prctl, tgkill, prlimit uint32
	cloneFlags, cloneRequired, emptyPath          uint32
	prctlAllowed                                  []uint32
}

func ld(k uint32) insn              { return insn{code: loadWord, k: k} }
func eq(k uint32, no uint8) insn    { return insn{code: jumpEQ, jf: no, k: k} }
func ret(k uint32) insn             { return insn{code: retWord, k: k} }
func mask(k uint32) insn            { return insn{code: andWord, k: k} }
func require(k uint32) []insn       { return []insn{{code: jumpEQ, jt: 1, k: k}, ret(refuse)} }
func arg(i uint32) uint32           { return 16 + 8*i }
func matchWord(at, v uint32) []insn { return append([]insn{ld(at)}, require(v)...) }

func filter(s specialCalls, ordinary []uint32, javaFD, pid uint32) []insn {
	b := []insn{ld(4), {code: jumpEQ, jt: 1, k: archX64}, ret(kill), ld(0)}
	when := func(n uint32, body ...insn) {
		b = append(b, eq(n, uint8(len(body))))
		b = append(b, body...)
	}
	body := append(matchWord(arg(0)+4, 0), matchWord(arg(0), javaFD)...)
	body = append(body, matchWord(arg(4)+4, 0)...)
	body = append(body, matchWord(arg(4), s.emptyPath)...)
	when(s.execAt, append(body, ret(allow))...)

	// clone3 arguments are behind a pointer; don't admit it. glibc may
	// retry with clone, where BPF can restrict it to in-group JVM threads.
	when(s.clone3, ret(noSys))
	body = append(matchWord(arg(0)+4, 0), ld(arg(0)), mask(^s.cloneFlags))
	body = append(body, require(0)...)
	body = append(body, ld(arg(0)), mask(s.cloneRequired))
	body = append(body, require(s.cloneRequired)...)
	when(s.clone, append(body, ret(allow))...)

	body = append(matchWord(arg(0)+4, 0), ld(arg(0)))
	for _, op := range s.prctlAllowed {
		body = append(body, eq(op, 1), ret(allow))
	}
	when(s.prctl, append(body, ret(refuse))...)
	body = append(matchWord(arg(0)+4, 0), matchWord(arg(0), pid)...)
	when(s.tgkill, append(body, ret(allow))...)
	body = append(matchWord(arg(2)+4, 0), matchWord(arg(2), 0)...)
	when(s.prlimit, append(body, ret(allow))...) // getters only

	for _, n := range ordinary {
		when(n, ret(allow))
	}
	return append(b, ret(refuse))
}
