"""The sealed test set for the automation/conversation decision.

Scored once, at the end of a round, then promoted to route_gold.py and
replaced — a set whose errors you have read is a set you will fit, however
carefully you mean not to. The previous two rounds are in route_gold.py for
exactly that reason.

117 rows rather than the last round's 48: at that size a single error moved
the score 2.1 points, which is wider than most of the differences worth
detecting. Here one error is 0.8.

Written before the training data it measures, and excluded from generation by
key — tests/test_route.py asserts that, because the slot lists generate
ordinary English and have reproduced a test row verbatim before.
"""

from __future__ import annotations

from .route_gold import AUTOMATION as A, CONVERSATION as C

# (message, label)
EXAMPLES: list[tuple[str, str]] = [
    # ---- automation: apps and windows
    ("bring up my calendar", A),
    ("get slack open", A),
    ("shut photoshop down", A),
    ("restart the browser", A),
    ("switch over to the other window", A),
    ("put these side by side", A),
    ("shrink this window down", A),
    ("move it to the left screen", A),

    # ---- automation: files
    ("where is that spreadsheet i made last tuesday", A),
    ("rename this folder to archive", A),
    ("move these into a new folder", A),
    ("make a folder for the tax stuff", A),
    ("empty the downloads folder", A),
    ("find the photos from christmas", A),
    ("duplicate this file", A),
    ("put these two documents together", A),

    # ---- automation: settings and hardware
    ("dim the screen a bit", A),
    ("put it on do not disturb", A),
    ("connect to the printer", A),
    ("set the display to night mode", A),
    ("disconnect the bluetooth headphones", A),
    ("join the guest wifi", A),
    ("turn the hotspot on", A),

    # ---- automation: machine complaints
    ("this laptop is dragging today", A),
    ("i am completely out of storage", A),
    ("the browser keeps crashing on me", A),
    ("something is chewing through my battery", A),
    ("there are downloads going back three years in here", A),
    ("my desktop has become a dumping ground", A),
    ("everything has slowed right down since this morning", A),
    ("the spinning wheel will not go away", A),
    ("my screen keeps going to sleep", A),

    # ---- automation: media, messaging, reminders
    ("skip this track", A),
    ("pause the video", A),
    ("turn the subtitles on", A),
    ("tell priya i am running late", A),
    ("fire off an email to the landlord", A),
    ("reply to that message from dave", A),
    ("set a reminder for the dentist on tuesday", A),
    ("put a meeting in for friday afternoon", A),
    ("set an alarm for half six", A),
    ("add milk to my shopping list", A),
    ("block out an hour tomorrow morning", A),

    # ---- automation: browser, clipboard, dev, output
    ("go to the bbc website", A),
    ("search for flights to lisbon", A),
    ("bookmark this page", A),
    ("clear all my cookies", A),
    ("copy this to the clipboard", A),
    ("paste it into the email", A),
    ("undo that last change", A),
    ("run the tests", A),
    ("install ffmpeg", A),
    ("kill the process on port 3000", A),
    ("record what is on my screen", A),
    ("grab a shot of just this window", A),
    ("print two copies of this", A),
    ("export this as a pdf", A),

    # ---- conversation: health, family, work
    ("my shoulder has been aching for days", C),
    ("i think i need glasses", C),
    ("i have been sleeping terribly", C),
    ("my nephew started school this week", C),
    ("mum rang twice yesterday", C),
    ("my brother is hopeless at keeping in touch", C),
    ("the review went better than i feared", C),
    ("i have three deadlines the same week", C),
    ("my manager is leaving in march", C),

    # ---- conversation: travel, food, weather, money
    ("the flight was delayed four hours", C),
    ("we are thinking about portugal in may", C),
    ("i have never been further north than york", C),
    ("i burnt the rice again", C),
    ("that place does the best pastries", C),
    ("it has not stopped raining since tuesday", C),
    ("the heat last summer was unbearable", C),
    ("everything has got so expensive", C),
    ("i am saving for a new bike", C),

    # ---- conversation: opinions and memories
    ("i thought the ending was rushed", C),
    ("that album has not aged well", C),
    ("i am not convinced it is worth it", C),
    ("he makes a fair point to be honest", C),
    ("we did that every year as kids", C),
    ("i used to play the piano badly", C),

    # ---- conversation: feelings, plans, pets, hobbies
    ("i am completely worn out", C),
    ("i feel much better about it now", C),
    ("that whole week was a blur", C),
    ("we are meeting at seven", C),
    ("i might go for a run later", C),
    ("the dog has been limping", C),
    ("my cat sleeps all day", C),
    ("i finally finished that jigsaw", C),
    ("i have taken up running again", C),

    # ---- conversation: the "out of" / "run out" seam
    ("we are out of coffee", C),
    ("i am out of ideas honestly", C),
    ("the shop had run out of everything", C),
    ("i have run out of patience with it", C),
    ("i am a bit out of practice", C),

    # ---- conversation: misc life
    ("the roadworks have been going on for months", C),
    ("the queue at the post office was out the door", C),
    ("the neighbours finally moved out", C),
    ("i left my umbrella on the train", C),
    ("nobody replied to the group chat", C),
    ("she has been on at me about it for weeks", C),
    ("i got soaked walking back", C),

    # ---- conversation: short forms
    ("oh brilliant", C),
    ("not again", C),
    ("fair point", C),
    ("i suppose so", C),
    ("what a week", C),

    # ---- the hard seam
    ("open the back door for the cat", C),
    ("open the downloads folder", A),
    ("clear out the shed", C),
    ("clear out my inbox", A),
    ("shut the curtains", C),
    ("shut down the laptop", A),
    ("i need to sort my head out", C),
    ("i need to sort these files out", A),
    ("my room is a tip", C),
    ("my drive is a tip", A),
]
