//go:build !unix

package maintenance

func syncStoreDir(string) error { return nil }

// Never enable destructive collection without exclusion across processes.
func lockStore(dir string, exclusive bool) (func(), error) {
	if exclusive {
		return nil, errStoreBusy
	}
	return func() {}, nil
}
