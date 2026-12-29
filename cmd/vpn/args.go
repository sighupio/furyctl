// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package vpn

import (
	"bufio"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/sighupio/furyctl/internal/vpnpki"
	iox "github.com/sighupio/furyctl/internal/x/io"
)

// ClientNameArg accepts exactly one valid client name, checked before any download.
func ClientNameArg(_ *cobra.Command, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("%w: expected one client name, got %d", ErrInvalidArguments, len(args))
	}

	if err := vpnpki.ValidateClientName(args[0]); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidArguments, err)
	}

	return nil
}

// Confirm prints warning and waits for "yes". It returns false when the user does not confirm.
func Confirm(warning string) (bool, error) {
	if _, err := fmt.Println(warning); err != nil {
		return false, fmt.Errorf("error while printing to stdout: %w", err)
	}

	if _, err := fmt.Println("Are you sure you want to continue? Only 'yes' will be accepted to confirm."); err != nil {
		return false, fmt.Errorf("error while printing to stdout: %w", err)
	}

	ok, err := iox.NewPrompter(bufio.NewReader(os.Stdin)).Ask("yes")
	if err != nil {
		return false, fmt.Errorf("error reading user input: %w", err)
	}

	return ok, nil
}
