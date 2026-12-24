package store

import (
	"bytes"
	"compress/flate"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/jackc/pgx/v5"
)

// maxContent stops damaged data from expanding without limit.
const maxContent = 64 << 20

// codec compresses old versions with one dictionary from the compression_dict table.
type codec struct {
	id      int
	dict    []byte
	writers sync.Pool // compressors are large, so they are used again
}

func (c *codec) compress(b []byte) ([]byte, error) {
	var out bytes.Buffer
	w, _ := c.writers.Get().(*flate.Writer)
	if w == nil {
		var err error
		if w, err = flate.NewWriterDict(&out, flate.DefaultCompression, c.dict); err != nil {
			return nil, err
		}
	} else {
		w.Reset(&out)
	}
	defer c.writers.Put(w)
	if _, err := w.Write(b); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func (c *codec) decompress(b []byte) ([]byte, error) {
	r := flate.NewReaderDict(bytes.NewReader(b), c.dict)
	defer r.Close()
	out, err := io.ReadAll(io.LimitReader(r, maxContent+1))
	if err == nil && len(out) > maxContent {
		err = errors.New("stored content is too large")
	}
	return out, err
}

// codecs remembers dictionaries, which never change once they are in the database.
type codecs struct {
	mu   sync.Mutex
	byID map[int]*codec
	last int
}

// newest returns the codec for new versions.
func (c *codecs) newest(ctx context.Context, tx pgx.Tx) (*codec, error) {
	c.mu.Lock()
	id := c.last
	c.mu.Unlock()
	if id == 0 {
		if err := tx.QueryRow(ctx, `SELECT coalesce(max(dict_id), 0) FROM compression_dict`).Scan(&id); err != nil {
			return nil, err
		}
		c.mu.Lock()
		c.last = id
		c.mu.Unlock()
	}
	return c.get(ctx, tx, id)
}

func (c *codecs) get(ctx context.Context, tx pgx.Tx, id int) (*codec, error) {
	c.mu.Lock()
	found := c.byID[id]
	c.mu.Unlock()
	if found != nil {
		return found, nil
	}
	var method string
	var dict []byte
	err := tx.QueryRow(ctx, `SELECT method, data FROM compression_dict WHERE dict_id = $1`, id).Scan(&method, &dict)
	if err != nil {
		return nil, fmt.Errorf("compression dictionary %d: %w", id, err)
	}
	if method != "deflate" {
		return nil, fmt.Errorf("compression dictionary %d uses unknown method %q", id, method)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byID[id] == nil {
		c.byID[id] = &codec{id: id, dict: dict}
	}
	return c.byID[id], nil
}
