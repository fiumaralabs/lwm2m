package store

// CredentialCommitBarrier serializes participating credential mutations with
// notification delivery. Configure it before concurrent use.
type CredentialCommitBarrier interface {
	Lock()
	Unlock()
}
