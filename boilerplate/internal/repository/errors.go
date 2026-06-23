package repository

import (
	"strings"
)

func isDuplicateEmailError(err error) bool {
	if err == nil {
		return false
	}

	message := strings.ToLower(err.Error())

	return (strings.Contains(message, "unique constraint failed") &&
		strings.Contains(message, "users.email")) ||
		(strings.Contains(message, "duplicate key value") &&
			(strings.Contains(message, "users_email") || strings.Contains(message, "(email)")))
}

func classifyUserWriteError(err error) error {
	if isDuplicateEmailError(err) {
		return ErrDuplicateEmail
	}

	return err
}
