package email

import (
	"fmt"
	"time"
)

func passwordResetCodeEmailTemplate(code, appName string, expiry time.Duration) (string, string) {
	subject := "Reset your password for " + appName
	body := fmt.Sprintf(`Enter this code in the browser where you requested to reset your password:

%s

After you submit a new password, we'll replace your current password, revoke old sessions, and create a new session for this browser.

This code expires in %s, can only be used once, and works only in the browser that requested it.

If you didn't request this, ignore this email. Support will never ask you for this code; do not share it with anyone.

Best,
The %s Team`, code, emailExpiryDescription(expiry), appName)

	return subject, body
}

func signInCodeEmailTemplate(code, appName string, expiry time.Duration) (string, string) {
	subject := "Your sign-in code for " + appName
	body := fmt.Sprintf(`Enter this code in the browser where you requested to sign in:

%s

This code expires in %s, can only be used once, and works only in the browser that requested it.

If you didn't request this code, ignore this email. Support will never ask you for this code; do not share it with anyone.

Best,
The %s Team`, code, emailExpiryDescription(expiry), appName)

	return subject, body
}

func recentAuthCodeEmailTemplate(code, appName string, expiry time.Duration) (string, string) {
	subject := "Confirm your identity for " + appName
	body := fmt.Sprintf(`Enter this code in the browser where you requested to confirm your identity:

%s

This code expires in %s, can only be used once, and works only in the browser session that requested it.

If you didn't request this code, ignore this email. Support will never ask you for this code; do not share it with anyone.

Best,
The %s Team`, code, emailExpiryDescription(expiry), appName)

	return subject, body
}

func emailExpiryDescription(expiry time.Duration) string {
	if expiry > 0 && expiry%time.Minute == 0 {
		minutes := int(expiry / time.Minute)
		if minutes == 1 {
			return "1 minute"
		}

		return fmt.Sprintf("%d minutes", minutes)
	}

	return expiry.String()
}

func welcomeEmailTemplate(name, dashboardURL, appName string) (string, string) {
	subject := fmt.Sprintf("Welcome to %s!", appName)
	body := fmt.Sprintf(`Hi %s,

Your email is verified and your account is active!

Get started: %s

If you have questions, reach out to our support team.

Best,
The %s Team`, name, dashboardURL, appName)

	return subject, body
}

func emailChangeCodeTemplate(name, code, appName string, expiry time.Duration) (string, string) {
	subject := "Verify your new email for " + appName
	body := fmt.Sprintf(`Hi %s,

Enter this code in the browser where you requested to change your email address:

%s

This code expires in %s, can only be used once, and works only in the browser session that requested it.

If you didn't request this change, ignore this email. Support will never ask you for this code; do not share it with anyone.

Best,
The %s Team`, name, code, emailExpiryDescription(expiry), appName)

	return subject, body
}

func emailChangeNotificationTemplate(name, newEmail, appName string) (string, string) {
	subject := "Email change requested for " + appName
	body := fmt.Sprintf(`Hi %s,

A request was made to change your email address to: %s

If this was you, enter the verification code sent to the new address to complete the change.

If you didn't request this change, your account may be compromised. Please secure your account immediately by changing your password.

Best,
The %s Team`, name, newEmail, appName)

	return subject, body
}

func accountDeletedEmailTemplate(name, appName string) (string, string) {
	subject := fmt.Sprintf("Your %s account has been deleted", appName)
	body := fmt.Sprintf(`Hi %s,

Your account has been permanently deleted from %s.

All your data, including your profile, files, and settings, has been removed from our systems.

If you didn't request this deletion, please contact our support team immediately, though we won't be able to recover your account.

We're sorry to see you go. If you change your mind, you're welcome to create a new account anytime.

Best,
The %s Team`, name, appName, appName)

	return subject, body
}

func oauthIdentityConnectedEmailTemplate(name, provider, providerEmail, appName string) (string, string) {
	subject := fmt.Sprintf("%s connected to your %s account", provider, appName)
	body := fmt.Sprintf(`Hi %s,

%s sign-in was connected to your %s account as: %s

If this was you, no action is needed.

If you didn't make this change, please secure your account immediately.

Best,
The %s Team`, name, provider, appName, providerEmail, appName)

	return subject, body
}

func oauthIdentityDisconnectedEmailTemplate(name, provider, providerEmail, appName string) (string, string) {
	subject := fmt.Sprintf("%s disconnected from your %s account", provider, appName)
	body := fmt.Sprintf(`Hi %s,

%s sign-in was disconnected from your %s account. The provider email was: %s

If this was you, no action is needed.

If you didn't make this change, please secure your account immediately.

Best,
The %s Team`, name, provider, appName, providerEmail, appName)

	return subject, body
}
