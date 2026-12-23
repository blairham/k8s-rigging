// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

//go:build !unix

package portstore

import (
	"context"
	"errors"
)

func lock(context.Context, string, bool) (func() error, error) {
	return nil, errors.ErrUnsupported
}
