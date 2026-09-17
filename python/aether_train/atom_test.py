"""Sealed test set for the atomicity decision. Scored once.

Same discipline as route_test.py, and for the same reason: the first router
scored 100% on a set it had been shaped against and 73.2% on one it had not.
Written before atom_generate.py existed.

THE RULE, applied to every row here:

  ATOMIC    — one dispatch action does it, and nothing is left to decide.
              The twelve kinds are click, type, hotkey, scroll, wait, shell,
              search_files, launch, open_url, search, done, respond.

  COMPOSITE — needs more than one action, OR needs a judgement about what to
              act on before any action can be chosen. "delete everything in
              downloads" is one shell command; "clean up my downloads" is a
              decision about what counts as junk, and only then a command.

The second clause is the one that matters. A step the executor cannot turn
into an action without thinking is not a step, it is a goal wearing a step's
clothes — and handing it to the dispatcher is how a plan starts clicking
blindly, which is the failure this whole layer exists to prevent.
"""

from __future__ import annotations

ATOMIC = "atomic"
COMPOSITE = "composite"

A = ATOMIC
C = COMPOSITE

# (step, label)
EXAMPLES: list[tuple[str, str]] = [
    # ---- atomic: one action, nothing left to decide
    ("open chrome", A),
    ("launch spotify", A),
    ("quit safari", A),
    ("click the send button", A),
    ("click ok", A),
    ("click the second result", A),
    ("type my email address", A),
    ("type hello world", A),
    ("press cmd s", A),
    ("hit escape", A),
    ("press enter", A),
    ("scroll down", A),
    ("scroll to the bottom", A),
    ("wait five seconds", A),
    ("wait for it to load", A),
    ("empty the trash", A),
    ("clear the cache", A),
    ("go to gmail", A),
    ("open youtube", A),
    ("find my lease", A),
    ("search my desktop for the invoice", A),
    ("delete everything in downloads", A),
    ("mute the volume", A),
    ("take a screenshot", A),
    ("switch to finder", A),
    ("close this tab", A),
    ("turn dark mode on", A),
    ("minimise this window", A),
    ("lock the screen", A),
    ("open the pdf on my desktop", A),

    # ---- composite: several actions, or a decision first
    ("book me a flight to lisbon", C),
    ("clean up my whole computer", C),
    ("organise my photos by year", C),
    ("reply to all my unread emails", C),
    ("set up my new laptop", C),
    ("make a budget spreadsheet from these receipts", C),
    ("send the report to everyone on the team", C),
    ("download the attachments and put them in one folder", C),
    ("find all the duplicate files and delete them", C),
    ("open chrome and search for train times", C),
    ("back up my documents to the external drive", C),
    ("unsubscribe me from all these newsletters", C),
    ("sort out my inbox", C),
    ("get my tax documents together", C),
    ("turn these photos into a pdf", C),
    ("set up a meeting with the team for next week", C),
    ("clean up my downloads", C),
    ("free up some space on this machine", C),
    ("go through my screenshots and bin the useless ones", C),
    ("install everything i need for the new project", C),
    ("work out why this is running so slowly", C),
    ("get the photos off my phone and sort them", C),
    ("tidy up the desktop and empty the trash", C),
    ("rename all these files properly", C),
    ("put together a summary of this month's spending", C),
    ("open slack and tell the team i am running late", C),
    ("update everything that is out of date", C),
    ("make this presentation look consistent", C),
    ("sort my music library out", C),
    ("archive anything older than a year", C),

    # ---- the seam: same verb, one action or many
    ("delete that file", A),
    ("delete the files i do not need", C),
    ("open the settings", A),
    ("open the right settings and turn wifi off", C),
    ("move that file to documents", A),
    ("move the important ones somewhere sensible", C),
    ("rename this file to final", A),
    ("rename these so they sort properly", C),
    ("close chrome", A),
    ("close everything i am not using", C),
    ("email this to priya", A),
    ("email everyone who has not replied", C),
    ("print this page", A),
    ("print the bits i need for the meeting", C),
]
