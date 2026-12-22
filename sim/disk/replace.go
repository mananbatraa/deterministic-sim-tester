package disk

import (
	"errors"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
)

// tempSuffix marks the file that Replace prepares.
const tempSuffix = ".tmp"

// Replace gives a file new content atomically: after a crash it has either the
// old content or the new one, and once done runs with a nil error it has the
// new one for good. The file need not exist.
//
// It is the usual recipe: write a temporary file, sync it, rename it over the
// old one, sync the directory. Leaving out any step loses data in some crash.
//
// If Replace returns an error, it did not get to the first sync and done will
// not run. A failure after that goes to done, which may be nil. Only one
// Replace per file may be in progress.
func Replace(ctx sim.Context, name string, data []byte, done func(ctx sim.Context, err error)) error {
	if done == nil {
		done = func(sim.Context, error) {}
	}
	d, temp := ctx.Disk(), name+tempSuffix
	// A crash may have left an old one behind.
	if err := d.Remove(temp); err != nil && !errors.Is(err, ErrNotExist) {
		return err
	}
	if err := d.Create(temp); err != nil {
		return err
	}
	if _, err := d.Append(temp, data); err != nil {
		return err
	}
	d.Sync(temp, func(ctx sim.Context, err error) {
		if err == nil {
			err = ctx.Disk().Rename(temp, name)
		}
		if err != nil {
			done(ctx, err)
			return
		}
		ctx.Disk().SyncDir(done)
	})
	return nil
}
