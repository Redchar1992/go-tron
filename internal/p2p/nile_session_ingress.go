package p2p

// NileSessionResult combines the existing session outputs with the optional
// one-shot history mode choice. HeadMatch is local only and never sent to the
// peer. It does not authorize announcements on the current connection.
type NileSessionResult struct {
	NileSessionMessages
	HeadMatch *NileHeadMatch
}

// ReceiveSession opts a serial driver into exact-head detection while using
// one entry for each deframed message on its bound connection generation.
// Do not fall back to another receive entry on error. The existing handlers
// own source, phase, view and deadline checks; routing itself performs none.
func (c *NileSourceCoordinator) ReceiveSession(source NileSyncSource, message []byte) (NileSessionResult, error) {
	if c.announcements == nil && len(message) != 0 && message[0] == nileHelloMessage {
		out, err := c.ReceiveHistoryHelloForTransition(source, message)
		return NileSessionResult{
			NileSessionMessages: NileSessionMessages{NileSourceMessages: NileSourceMessages{Summary: out.Summary}},
			HeadMatch:           out.HeadMatch,
		}, err
	}
	out, err := c.ReceiveWithKeepalive(source, message)
	return NileSessionResult{NileSessionMessages: out}, err
}
