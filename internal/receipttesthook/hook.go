// Package receipttesthook provides a synchronization point for internal tests.
package receipttesthook

// AfterReceiptCommit is nil outside tests. Tests set it before starting workers
// and clear it after they have all stopped.
var AfterReceiptCommit func()
