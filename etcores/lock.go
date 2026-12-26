package etcores

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"

	"github.com/YuanZhe-99/MyGo-Helper/fsutil"
)

// ErrInUse reports an active installation or runtime lease during Remove.
var ErrInUse = errors.New("etcores: tag in use")

// cacheLock holds a persistent lock file open until release or process exit.
// Never unlink lock files, since existing waiters must share the same inode.
func cacheLock(ctx context.Context, name string, exclusive, wait bool) (func(), error) {
	if link, err := fsutil.IsReparseOrSymlink(name); err != nil {
		return nil, err
	} else if link {
		return nil, fsutil.ErrSymlink
	}
	f, err := os.OpenFile(name, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	for {
		if err = ctx.Err(); err != nil {
			break
		}
		err = tryLock(f, exclusive)
		if err == nil {
			return sync.OnceFunc(func() { unlockFile(f) }), nil
		}
		if !wait || !errors.Is(err, ErrInUse) {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(40 * time.Millisecond):
		}
	}
	_ = f.Close()
	return nil, err
}
