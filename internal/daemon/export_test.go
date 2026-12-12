package daemon

// SameRecord exposes sameRecord to the specs.
var SameRecord = sameRecord

// LimitTouched lowers how many linked pull requests the committed rule
// remembers, so the specs can reach the cap.
func (d *Daemon) LimitTouched(n int) { d.inf.touchedCap = n }

// LimitOriginals lowers how many reads of backports' originals are
// remembered, so the specs can reach the cap.
func (d *Daemon) LimitOriginals(n int) { d.inf.originalsCap = n }
