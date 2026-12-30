package codelist

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, content string) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "codes.txt")
	if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestRead(t *testing.T) {
	csv := "\uFEFF\"NUM\",\"NAME\",\"STATE\"\r\n\"1-8\",\"One, \"\"quoted\"\"\nin two lines\",\"on\"\r\n\"2-6\",\"Two\",\"off\"\r\n"
	got, err := Read(Table{Files: []string{write(t, csv)}, Code: "NUM", Text: "NAME", Only: map[string]string{"STATE": "on"}}, Table{})
	if want := "[{1-8 One, \"quoted\"\nin two lines []}]"; err != nil || fmt.Sprint(got) != want {
		t.Errorf("CSV: %v %v, want %s", got, err, want)
	}

	concepts := "id\tactive\r\n10\t1\r\n11\t1\r\n12\t0\r\n"
	relations := "from\tto\ttype\tactive\tnote\n11\t10\tisa\t1\ta \" alone\n11\t12\tisa\t0\t\n11\t10\tisa\t1\ttwice\n10\t11\tother\t1\t\n"
	ups := Table{Files: []string{write(t, relations)}, Code: "from", Up: "to", Only: map[string]string{"type": "isa", "active": "1"}}
	got, err = Read(Table{Files: []string{write(t, concepts), write(t, "id\tactive\n20\t1\n")}, Code: "id"}, ups)
	if want := "[{10  []} {11  [10]} {12  []} {20  []}]"; err != nil || fmt.Sprint(got) != want {
		t.Errorf("tabs: %v %v, want %s", got, err, want)
	}

	for name, tt := range map[string]struct{ codes, column, up, problem string }{
		"no such column": {"a,b\n1,2\n", "c", "", "no column"},
		"twice":          {"a,b\n1,2\n1,3\n", "a", "", "line 3: the code \"1\" is there twice"},
		"short line":     {"a\tb\n1\t2\n3\n", "a", "", "line 3 has 1 columns"},
		"empty code":     {"a,b\n,2\n", "a", "", "line 2: the code is empty"},
		"no codes":       {"a,b\n", "a", "", "no codes"},
		"empty file":     {"", "a", "", "no first line"},
		"space":          {"a,b\n1 ,2\n", "a", "", "line 2"},
		"not UTF-8":      {"a,b\n\xff,2\n", "a", "", "line 2"},
		"too long":       {"a,b\n" + strings.Repeat("9", 300) + ",2\n", "a", "", "too long"},
		"unknown wider":  {"a,b\n1,2\n", "a", "b", "not in the list"},
	} {
		if _, err := Read(Table{Files: []string{write(t, tt.codes)}, Code: tt.column, Up: tt.up}, Table{}); err == nil || !strings.Contains(err.Error(), tt.problem) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
