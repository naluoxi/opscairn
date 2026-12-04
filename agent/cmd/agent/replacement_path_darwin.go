package main

func sameRecoveryPath(string, string) bool { return false }

func validateRecoveryDirectory(path string) error { return privateIdentityDirectory(path) }

func recoveryAuxiliaryFile(name string, allowEmpty bool) error {
	_, err := privateIdentityFile(name, allowEmpty)
	return err
}
