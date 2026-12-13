//go:build !unix

package secrets

import "os"

const readFlags = os.O_RDONLY
