//go:build !unix

package extension

import "os"

const readFlags = os.O_RDONLY
