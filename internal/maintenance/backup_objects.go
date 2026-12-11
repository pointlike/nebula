package maintenance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type objectHeader struct {
	Digest [sha256.Size]byte
	Size   int64
}

// Verify even unreferenced objects. A backup streams the same bytes into
// dst. Producers publish by rename; ignore temporary files and ownership
// markers, and do not descend into any other directories.
func scanObjects(ctx context.Context, store string, dst io.Writer) error {
	if store == "" {
		return nil
	}
	root, err := os.OpenRoot(filepath.Join(store, "sha256"))
	if err != nil {
		return err
	}
	defer root.Close()
	buf := make([]byte, 128<<10)
	return readObjectDir(ctx, root, ".", func(info os.FileInfo) error {
		sum, ok := strings.CutSuffix(info.Name(), ".tar")
		if !ok {
			return nil
		}
		if !lowerHex(sum, 64) || !info.Mode().IsRegular() {
			return errors.New("invalid object in sha256 directory")
		}
		f, err := root.Open(info.Name())
		if err != nil {
			return err
		}
		defer f.Close()
		if now, err := f.Stat(); err != nil || !os.SameFile(info, now) {
			return errors.New("artifact changed while opening")
		}
		obj := objectHeader{Size: info.Size()}
		hex.Decode(obj.Digest[:], []byte(sum)) // already validated
		if dst != nil {
			if err := binary.Write(dst, binary.BigEndian, obj); err != nil {
				return err
			}
		}
		return obj.copy(ctx, dst, f, buf)
	})
}

func (obj objectHeader) copy(ctx context.Context, dst io.Writer, src io.Reader, buf []byte) error {
	h := sha256.New()
	var out io.Writer = h
	if dst != nil {
		out = io.MultiWriter(h, dst)
	}
	if err := copyBytes(ctx, out, src, obj.Size, buf); err != nil {
		return err
	}
	if !bytes.Equal(h.Sum(nil), obj.Digest[:]) {
		return errors.New("artifact digest mismatch")
	}
	return nil
}

func openRegular(path string) (*os.File, int64, error) {
	before, err := regular(path)
	if err != nil {
		return nil, 0, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	after, err := f.Stat()
	if err != nil || !os.SameFile(before, after) {
		f.Close()
		return nil, 0, errors.New("file changed while opening")
	}
	return f, after.Size(), nil
}

// One buffer per pass, including cancellation points inside large files.
func copyBytes(ctx context.Context, w io.Writer, r io.Reader, n int64, buf []byte) error {
	for n > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		b := buf[:min(int64(len(buf)), n)]
		if _, err := io.ReadFull(r, b); err != nil {
			return err
		}
		if _, err := w.Write(b); err != nil {
			return err
		}
		n -= int64(len(b))
	}
	return nil
}
