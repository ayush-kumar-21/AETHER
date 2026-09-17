package skills

import (
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/azuredrive/aether/backend/sys"
)

// Sending messages through the user's own Messages and Mail accounts.
//
// Both entry points address a *handle* — a phone number, Apple ID, or email
// address — that ResolveRecipients has already resolved and the user has
// already confirmed. Neither should be called on an unconfirmed recipient: a
// sent message cannot be recalled.

// SendError is returned when a message could not be handed to the sending app.
//
// Distinct from sys.ScriptError: this means the script ran fine and the app
// declined the handle, which the user fixes by giving a different address
// rather than by granting a permission.
type SendError struct{ Message string }

func (e *SendError) Error() string { return e.Message }

// sendMessageScript addresses a handle through Messages.
//
// Messages exposes a handle either as a `participant` or as a `buddy` depending
// on the macOS release and how the account is configured, and the service may
// be iMessage or SMS. Trying each combination in turn is what makes this work
// across versions instead of only on the machine it was written on. The first
// success returns immediately.
const sendMessageScript = `
tell application "Messages"
    set theBody to %s
    set theHandle to %s

    try
        set imServices to (every service whose service type = iMessage)
    on error
        set imServices to {}
    end try

    repeat with s in imServices
        try
            send theBody to participant theHandle of s
            return "SENT:iMessage"
        end try
    end repeat

    repeat with s in imServices
        try
            send theBody to buddy theHandle of s
            return "SENT:iMessage"
        end try
    end repeat

    try
        set smsServices to (every service whose service type = SMS)
    on error
        set smsServices to {}
    end try

    repeat with s in smsServices
        try
            send theBody to participant theHandle of s
            return "SENT:SMS"
        end try
    end repeat

    return "FAILED"
end tell
`

// sendEmailScript composes and sends through Mail.
//
// `visible:false` keeps a composer window from stealing focus mid-send, which
// on the automation path would put a window in front of whatever the next step
// is about to look at.
const sendEmailScript = `
tell application "Mail"
    set newMsg to make new outgoing message with properties {subject:%s, content:%s, visible:false}
    tell newMsg
        make new to recipient at end of to recipients with properties {address:%s}
    end tell
    send newMsg
    return "SENT:Mail"
end tell
`

// SendIMessage sends body to handle via Messages, returning the service used.
func SendIMessage(handle, body string) (string, error) {
	if strings.TrimSpace(handle) == "" {
		return "", &SendError{"No recipient handle was supplied."}
	}
	if strings.TrimSpace(body) == "" {
		return "", &SendError{"Refusing to send an empty message."}
	}

	script := fmt.Sprintf(sendMessageScript,
		sys.AsLiteral(body), sys.AsLiteral(strings.TrimSpace(handle)))
	result, err := sys.RunAppleScript(script, 30*time.Second)
	if err != nil {
		return "", err
	}

	if !strings.HasPrefix(result, "SENT:") {
		return "", &SendError{fmt.Sprintf(
			"Messages could not reach '%s'. The handle may not be registered "+
				"with iMessage, and no SMS relay is configured.", handle)}
	}

	service := strings.SplitN(result, ":", 2)[1]
	// The handle is deliberately not logged, for the reason safety.Check gives
	// for not logging a matched term: a log file is still the system, and who
	// the user messages is exactly the part worth keeping out of it. The
	// service and the size are what a failure report actually needs.
	log.Printf("[aether] message sent via %s (%d chars)", service, len(body))
	return service, nil
}

// SendEmail sends an email to handle through Mail, returning the service used.
func SendEmail(handle, subject, body string) (string, error) {
	if strings.TrimSpace(handle) == "" {
		return "", &SendError{"No recipient address was supplied."}
	}
	if strings.TrimSpace(body) == "" {
		return "", &SendError{"Refusing to send an empty message."}
	}

	if subject == "" {
		subject = "(no subject)"
	}
	script := fmt.Sprintf(sendEmailScript,
		sys.AsLiteral(subject), sys.AsLiteral(body), sys.AsLiteral(strings.TrimSpace(handle)))
	result, err := sys.RunAppleScript(script, 30*time.Second)
	if err != nil {
		return "", err
	}

	if !strings.HasPrefix(result, "SENT:") {
		return "", &SendError{fmt.Sprintf("Mail could not send to '%s'.", handle)}
	}

	// Neither the address nor the subject is logged — see the note on the
	// iMessage path above. A subject line is the user's own words as much as
	// the body is.
	log.Printf("[aether] email sent (%d chars)", len(body))
	return "Mail", nil
}

// PermissionHint turns a failure into advice the user can act on.
//
// A denial and an ordinary error need completely different messages: one is
// fixed by a System Settings toggle and the other is not, and telling somebody
// to retry a thing that will keep failing is worse than saying nothing.
func PermissionHint(err error, app string) string {
	if sys.Denied(err) {
		return fmt.Sprintf(
			"macOS blocked Aether from controlling %s. Grant it under System "+
				"Settings → Privacy & Security → Automation → Aether (or your "+
				"terminal), then try again.", app)
	}
	var sendErr *SendError
	if errors.As(err, &sendErr) {
		return sendErr.Message
	}
	return err.Error()
}
