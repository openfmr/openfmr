// Package codelist reads code systems from the tables that their publishers give out, such as the CSV
// file of LOINC and the release files of SNOMED CT. It knows none of them: the caller names the columns.
package codelist

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

// The largest known code systems have about 500,000 codes.
const (
	maxCodes  = 5_000_000
	maxCode   = 200
	maxText   = 5000
	maxParent = 1000
)

// Table names the columns of a file. The first line has their names.
type Table struct {
	Files []string
	Code  string            // the column with the code
	Text  string            // the column with its display text, or ""
	Up    string            // the column with the code that is one step wider, or ""
	Only  map[string]string // only lines with these values in these columns
}

// Entry is one code.
type Entry struct {
	Code, Display string
	Parents       []string
}

// Read reads the codes, and then from ups, which may have no files, what is wider than what. It
// refuses to guess: a code that is there twice, or a wider code that is not there, is an error.
func Read(codes, ups Table) ([]Entry, error) {
	if len(codes.Files) == 0 || codes.Code == "" {
		return nil, errors.New("a file and the name of its column with the codes are needed")
	}
	var list []Entry
	at := map[string]int{}
	err := codes.each(func(code, text, up string) error {
		if _, twice := at[code]; twice {
			return fmt.Errorf("the code %q is there twice", code)
		}
		if len(list) >= maxCodes {
			return fmt.Errorf("there are more than %d codes", maxCodes)
		}
		at[code] = len(list)
		e := Entry{Code: code, Display: text}
		if up != "" {
			e.Parents = []string{up}
		}
		list = append(list, e)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, errors.New("no codes were found; look at the names of the columns and at -only")
	}
	if len(ups.Files) > 0 {
		if ups.Code == "" || ups.Up == "" {
			return nil, errors.New("the file with wider codes needs the names of two columns")
		}
		err := ups.each(func(code, _, up string) error {
			i, ok := at[code]
			if !ok {
				return fmt.Errorf("the code %q is not in the list of codes", code)
			}
			if up != "" && !slices.Contains(list[i].Parents, up) {
				if len(list[i].Parents) >= maxParent {
					return fmt.Errorf("the code %q has more than %d wider codes", code, maxParent)
				}
				list[i].Parents = append(list[i].Parents, up)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	for _, e := range list {
		for _, up := range e.Parents {
			if _, ok := at[up]; !ok {
				return nil, fmt.Errorf("%q is wider than %q, but is not in the list of codes", up, e.Code)
			}
		}
	}
	return list, nil
}

func (t Table) each(fn func(code, text, up string) error) error {
	for _, name := range t.Files {
		if err := t.file(name, fn); err != nil {
			return fmt.Errorf("%s: %w", filepath.Base(name), err)
		}
	}
	return nil
}

func (t Table) file(name string, fn func(code, text, up string) error) error {
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	next, err := rows(bufio.NewReaderSize(f, 1<<16))
	if err != nil {
		return err
	}
	head, _, err := next()
	if err != nil {
		return errors.New("it has no first line with the names of the columns")
	}
	head = slices.Clone(head)
	column := func(want string) (int, error) {
		if want == "" {
			return -1, nil
		}
		if i := slices.Index(head, want); i >= 0 {
			return i, nil
		}
		return 0, fmt.Errorf("it has no column %q, only %q", want, head[:min(len(head), 40)])
	}
	code, err := column(t.Code)
	if err != nil {
		return err
	}
	text, err := column(t.Text)
	if err != nil {
		return err
	}
	up, err := column(t.Up)
	if err != nil {
		return err
	}
	only := map[int]string{}
	for name, value := range t.Only {
		i, err := column(name)
		if err != nil {
			return err
		}
		only[i] = value
	}
	for {
		row, line, err := next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if len(row) != len(head) {
			return fmt.Errorf("line %d has %d columns, and the first line has %d", line, len(row), len(head))
		}
		wanted := true
		for i, value := range only {
			wanted = wanted && row[i] == value
		}
		if !wanted {
			continue
		}
		get := func(i int) string {
			if i < 0 {
				return ""
			}
			return strings.Clone(row[i]) // a slice would keep the whole line in memory
		}
		c, d, u := get(code), get(text), get(up)
		switch {
		case c == "":
			err = errors.New("the code is empty")
		case !good(c, maxCode) || !good(u, maxCode) || strings.TrimSpace(c) != c || strings.TrimSpace(u) != u:
			err = errors.New("it has a code that is too long or has characters that a code can't have")
		case !good(d, maxText):
			err = errors.New("it has a text that is too long or is not UTF-8")
		default:
			err = fn(c, d, u)
		}
		if err != nil {
			return fmt.Errorf("line %d: %w", line, err)
		}
	}
}

func good(s string, most int) bool {
	return len(s) <= most && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

// rows returns a function for the lines of a file. If the first line has a tab, tabs separate the
// columns and quotes mean nothing, as in SNOMED CT. If not, it is CSV.
func rows(r *bufio.Reader) (func() ([]string, int, error), error) {
	if start, _ := r.Peek(3); bytes.Equal(start, []byte("\uFEFF")) {
		_, _ = r.Discard(3)
	}
	start, err := r.Peek(1 << 16)
	if err != nil && err != io.EOF {
		return nil, err
	}
	first, _, _ := bytes.Cut(start, []byte("\n"))
	if !bytes.Contains(first, []byte("\t")) {
		c := csv.NewReader(r)
		c.FieldsPerRecord, c.ReuseRecord = -1, true
		return func() ([]string, int, error) {
			row, err := c.Read()
			if err != nil {
				return nil, 0, err
			}
			line, _ := c.FieldPos(0)
			return row, line, nil
		}, nil
	}
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 1<<16), 1<<20)
	line := 0
	return func() ([]string, int, error) {
		if !s.Scan() {
			if s.Err() != nil {
				return nil, 0, s.Err()
			}
			return nil, 0, io.EOF
		}
		line++
		return strings.Split(strings.TrimSuffix(s.Text(), "\r"), "\t"), line, nil
	}, nil
}
