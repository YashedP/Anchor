package email

import "fmt"

func forgotPasswordEmailTemplate(signInURL, appName string) (string, string) {
	subject := "Reset your password for " + appName
	body := fmt.Sprintf(`You requested to reset your password. Open this link to continue to the password reset form:
%s

After you submit a new password, we'll replace your current password, revoke old sessions, and create a new session for this browser.

This link expires in 10 minutes and can only be used once.

If you didn't request this, you can safely ignore this email. Your password won't be changed.

Best,
The %s Team`, signInURL, appName)

	return subject, body
}

func magicLinkEmailTemplate(magicURL, appName string) (string, string) {
	subject := "Sign in to " + appName
	body := fmt.Sprintf(`Click this link to sign in to your account:
%s

This link expires in 10 minutes and can only be used once.

Only open this link if you requested it. Opening it can approve sign-in for the browser or device that requested the email.

If you didn't request this, do not open the link. You can safely ignore this email.

Best,
The %s Team`, magicURL, appName)

	return subject, body
}

func recentAuthMagicLinkEmailTemplate(magicURL, appName string) (string, string) {
	subject := "Confirm your identity for " + appName
	body := fmt.Sprintf(`Open this link to confirm your identity:
%s

This link expires in 10 minutes and can only be used once from the browser session that requested it.

Only open this link if you are trying to confirm your identity. Opening it can approve the browser session that requested it to continue sensitive account actions.

If you didn't request this, do not open the link. You can safely ignore this email.

Best,
The %s Team`, magicURL, appName)

	return subject, body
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

func emailChangeVerificationTemplate(name, verifyURL, appName string) (string, string) {
	subject := "Verify your new email for " + appName
	body := fmt.Sprintf(`Hi %s,

You requested to change your email address. Please verify your new email by clicking this link:
%s

This link expires in 24 hours.

If you didn't request this change, you can safely ignore this email.

Best,
The %s Team`, name, verifyURL, appName)

	return subject, body
}

func emailChangeNotificationTemplate(name, newEmail, appName string) (string, string) {
	subject := "Email change requested for " + appName
	body := fmt.Sprintf(`Hi %s,

A request was made to change your email address to: %s

If this was you, please verify the new email address by clicking the link we sent to it.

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
