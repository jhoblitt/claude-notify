package lookup

// Waiting returns how many calls to Created are waiting on a read.
func (t *Transcripts) Waiting() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.waiting
}
