package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/account"
)

// Bad arguments fail before any connection (url is empty: connecting would
// say DATABASE_URL is required).
func TestHospitalsReleaseAccountsArgsCheckedFirst(t *testing.T) {
	run := func(args ...string) error {
		return seed(context.Background(), append([]string{"hospitals", "release-accounts"}, args...), "", strings.NewReader(""), &bytes.Buffer{})
	}
	for _, args := range [][]string{
		{},
		{"PLT"},
		{"PLT", "--by"},
		{"PLT", "admin@synthetic.example"},
		{"PLT", "--by", "admin@synthetic.example", "EXTRA"},
		{"--by", "admin@synthetic.example", "PLT"},
		{"PLT", "--by", "-h"},
		{"PLT", "--by", "not an email"},
		{"PLT", "--operator", "admin@synthetic.example"},
	} {
		if err := run(args...); !errors.Is(err, errReleaseArgs) {
			t.Errorf("%v: %v", args, err)
		}
	}
	if err := run("not a code", "--by", "admin@synthetic.example"); !errors.Is(err, account.ErrBadHospitalRef) {
		t.Errorf("bad ref: %v", err)
	}
	if err := run("PLT", "--by", "admin@synthetic.example"); err == nil || !strings.Contains(err.Error(), "DATABASE_URL") {
		t.Errorf("good args, no url: %v", err)
	}
}
