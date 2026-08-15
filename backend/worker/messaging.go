package worker

import (
	"log"
	"strings"

	"github.com/azuredrive/aether/backend/msgintent"
	"github.com/azuredrive/aether/backend/protocol"
	"github.com/azuredrive/aether/backend/skills"
	"github.com/azuredrive/aether/backend/sys"
)

// The messaging skill path — Contacts plus Messages or Mail, via AppleScript.
//
// The command bar deliberately stays visible for this path: there are no
// simulated keystrokes to interfere with, and the user needs to read who the
// message is addressed to before it goes out.

func (w *Worker) runMessaging(intent msgintent.Intent) {
	channelLabel := "message"
	prefer := "phone"
	if intent.Channel == msgintent.ChannelEmail {
		channelLabel, prefer = "email", "email"
	}

	w.emit(protocol.Status("Looking up " + intent.Recipient + " …"))

	// --- 1. Who is this actually going to? ---
	candidates, err := w.messages.ResolveRecipients(intent.Recipient, prefer)
	if err != nil {
		if sys.Denied(err) {
			w.emit(protocol.Errorf("%s", "macOS blocked Aether from reading Contacts. "+
				"Grant access under System Settings → Privacy & Security → "+
				"Contacts, then try again."))
		} else {
			w.emit(protocol.Errorf("Could not search Contacts: %v", err))
		}
		return
	}

	if len(candidates) == 0 {
		w.emit(protocol.Errorf("No contact matches “%s”. Try their full name as it "+
			"appears in Contacts, or give me the number or address directly.",
			intent.Recipient))
		return
	}

	// Two candidates too close to separate is the user's call, not Aether's.
	// Picking the higher score silently is how a message addressed to one Sarah
	// reaches the other.
	if skills.IsAmbiguous(candidates) {
		shown := candidates
		if len(shown) > 4 {
			shown = shown[:4]
		}
		names := make([]string, len(shown))
		for i, c := range shown {
			names[i] = c.Describe()
		}
		w.emit(protocol.Response("“" + intent.Recipient + "” matches more than one contact: " +
			strings.Join(names, ", ") + ". Which one did you mean? Say the full " +
			"name and I'll send it."))
		return
	}

	target := candidates[0]

	// --- 2. Confirm before anything leaves the machine ---
	if !w.askConfirmation(confirmationSummary(intent, target)) {
		w.emit(protocol.Response("Cancelled — no " + channelLabel + " was sent."))
		return
	}

	// --- 3. Send ---
	w.emit(protocol.Status("Sending to " + target.DisplayName + " …"))

	var sentVia string
	if intent.Channel == msgintent.ChannelEmail {
		sentVia, err = w.messages.SendEmail(target.Handle, intent.Subject, intent.Body)
	} else {
		sentVia, err = w.messages.SendIMessage(target.Handle, intent.Body)
	}
	if err != nil {
		app := "Messages"
		if intent.Channel == msgintent.ChannelEmail {
			app = "Mail"
		}
		w.emit(protocol.Errorf("%s", skills.PermissionHint(err, app)))
		return
	}

	log.Printf("[aether] message delivered to %s via %s", target.Handle, sentVia)
	w.emit(protocol.Response("Sent to " + target.Describe() + " via " + sentVia +
		": “" + intent.Body + "”"))
}

// confirmationSummary is the exact wording the user approves — recipient,
// channel, and body.
//
// Everything that determines where the text lands is spelled out, because this
// screen is the last point at which a wrong contact or a garbled body can be
// caught.
func confirmationSummary(intent msgintent.Intent, target skills.Recipient) string {
	via, noun := "Messages", "message"
	if intent.Channel == msgintent.ChannelEmail {
		via, noun = "Mail", "email"
	}

	lines := []string{
		"Send this " + noun + " via " + via + "?",
		"To:  " + target.Describe(),
	}
	if intent.Channel == msgintent.ChannelEmail && intent.Subject != "" {
		lines = append(lines, "Subject:  "+intent.Subject)
	}
	lines = append(lines,
		"Message:  “"+intent.Body+"”",
		"↵ to send · esc to cancel")
	return strings.Join(lines, "\n")
}
