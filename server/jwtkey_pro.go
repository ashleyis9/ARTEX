package server

// jwtKeySnapshot returns the current HS256 signing key under the read lock.
// Used by cyberspace evidence receipts, which HMAC an observation with the
// server key; the key only changes at startup in this tree.
func (s *Server) jwtKeySnapshot() []byte {
	s.jwtKeyMu.RLock()
	defer s.jwtKeyMu.RUnlock()
	return s.jwtKey
}
