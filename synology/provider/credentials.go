package provider

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

// #nosec G101 -- the name of an environment variable, not a credential.
const SYNOLOGY_PASSWORD_FILE_ENV_VAR = "SYNOLOGY_PASSWORD_FILE"

// isSet reports whether a configuration value is known and not empty.
func isSet(v types.String) bool {
	return !v.IsNull() && !v.IsUnknown() && v.ValueString() != ""
}

// resolvePassword returns the password to sign in with: from password or
// password_file in configuration, or else from SYNOLOGY_PASSWORD or
// SYNOLOGY_PASSWORD_FILE. Configuration wins over the environment, as for
// every other argument; two sources at the same level are refused, since
// either choice could sign in with a password the user did not mean.
func resolvePassword(password, passwordFile types.String) (string, error) {
	switch {
	case isSet(password) && isSet(passwordFile):
		return "", errors.New("set password or password_file, not both")
	case isSet(password):
		return password.ValueString(), nil
	case isSet(passwordFile):
		return readPasswordFile(passwordFile.ValueString())
	}

	fromEnv := os.Getenv(SYNOLOGY_PASSWORD_ENV_VAR)
	fileFromEnv := os.Getenv(SYNOLOGY_PASSWORD_FILE_ENV_VAR)
	switch {
	case fromEnv != "" && fileFromEnv != "":
		return "", fmt.Errorf(
			"%s and %s are both set: set one",
			SYNOLOGY_PASSWORD_ENV_VAR,
			SYNOLOGY_PASSWORD_FILE_ENV_VAR,
		)
	case fromEnv != "":
		return fromEnv, nil
	case fileFromEnv != "":
		return readPasswordFile(fileFromEnv)
	}
	return "", nil
}

// readPasswordFile reads a password from a file, without the line break an
// editor or `echo` leaves at its end.
func readPasswordFile(name string) (string, error) {
	// #nosec G304 G703 -- reading the file the user names for the password is the point.
	b, err := os.ReadFile(filepath.Clean(name))
	if err != nil {
		return "", fmt.Errorf("reading the password file: %w", err)
	}
	password := strings.TrimRight(string(b), "\r\n")
	if password == "" {
		return "", fmt.Errorf("the password file %q is empty", name)
	}
	return password, nil
}
