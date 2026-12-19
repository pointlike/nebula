//go:build !unix

package maintenance

func syncStoreDir(string) error { return nil }

// Never enable destructive collection without exclusion across processes.
func lockStore(dir string, lock storeLockMode) (func(), error) {
	if lock == exclusiveStore {
		return nil, errStoreBusy
	}
	return func() {}, nil
}
