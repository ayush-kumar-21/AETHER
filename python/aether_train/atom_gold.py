"""Dev set for the atomicity decision. Iterate against this one freely.

atom_test.py is the sealed set and states the rule; this file applies it.
Kept disjoint from it by tests/test_atom.py, and excluded from generation by
key like every other evaluation set here.

`hard` marks the rows where the verb is identical on both sides and only the
object decides — those are the rows the whole layer exists for, and an
average that hides them is not worth reading.
"""

from __future__ import annotations

from .atom_test import ATOMIC, COMPOSITE

A = ATOMIC
C = COMPOSITE

# (step, label, hard)
EXAMPLES: list[tuple[str, str, bool]] = [
    # atomic
    ("open finder", A, False),
    ("start zoom", A, False),
    ("close the window", A, False),
    ("click the blue button", A, False),
    ("click continue", A, False),
    ("type the password", A, False),
    ("enter my postcode", A, False),
    ("press cmd q", A, False),
    ("hit tab", A, False),
    ("scroll up a bit", A, False),
    ("wait ten seconds", A, False),
    ("wait for the page", A, False),
    ("clear my browser history", A, False),
    ("go to my bank", A, False),
    ("open reddit", A, False),
    ("find the spreadsheet", A, False),
    ("search documents for the contract", A, False),
    ("turn bluetooth off", A, False),
    ("volume down", A, False),
    ("screenshot this window", A, False),
    ("switch to slack", A, False),
    ("make this full screen", A, False),
    ("copy that", A, False),
    ("paste it here", A, False),
    ("undo that", A, False),
    ("eject the usb stick", A, False),
    ("lock it", A, False),
    ("mute me", A, False),

    # composite
    ("plan my week", C, False),
    ("sort my life admin out", C, False),
    ("get everything ready for the demo", C, False),
    ("find out what is using all my storage", C, False),
    ("write up notes from that meeting and send them round", C, False),
    ("collect all the invoices from this year", C, False),
    ("make my desktop usable again", C, False),
    ("deal with my notifications", C, False),
    ("set everything up the way i had it before", C, False),
    ("go through these and pick the good ones", C, False),
    ("compare these two documents and tell me what changed", C, False),
    ("download them all and rename them", C, False),
    ("open the report and email it to finance", C, False),
    ("figure out why the wifi keeps dropping", C, False),
    ("sort these into folders by month", C, False),
    ("get rid of anything i have not opened in a year", C, False),
    ("tidy this up however you think best", C, False),
    ("prepare the slides for monday", C, False),

    # the seam: same verb, the object decides
    ("open that document", A, True),
    ("open whatever i was working on yesterday", C, True),
    ("delete that screenshot", A, True),
    ("delete the screenshots i do not want", C, True),
    ("move this into documents", A, True),
    ("move the ones that matter into documents", C, True),
    ("close spotify", A, True),
    ("close all the apps i am not using", C, True),
    ("email the invoice to dave", A, True),
    ("email the invoice to whoever needs it", C, True),
    ("rename this to draft", A, True),
    ("rename these sensibly", C, True),
    ("print the first page", A, True),
    ("print whatever i need for tomorrow", C, True),
    ("clear the downloads folder", A, True),
    ("clear out the junk from downloads", C, True),
    ("find the invoice from march", A, True),
    ("find every invoice i have ever been sent", C, True),
    ("copy this file to the drive", A, True),
    ("copy the important stuff to the drive", C, True),
]
