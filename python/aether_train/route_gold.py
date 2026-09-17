"""The held-out evaluation set for the automation/conversation decision.

This is the most consequential routing call in the product: it decides
whether Aether answers you or starts driving your mouse. Getting it wrong in
one direction hides the command bar and moves the pointer when you wanted a
reply; in the other it answers a chore with a sentence.

Every row is a message that would actually *reach* that decision. Three
filters run first (see worker/routing.go), and writing rows that never get
past them would measure nothing:

  - questionForm rejects anything opening with what/why/how/is/can I/tell
    me/explain and the rest, so there are no questions here.
  - The trained intent classifier must have said general_chat, so no
    greetings, thanks, farewells or "who are you".
  - Under three words never reaches it either.

So: statements, imperatives and observations. The hard ones are marked, and
they are hard for a reason worth stating — the rule the model is given is
that a complaint about the *machine's state* implies a fix and is
automation, while a complaint about the user's life is conversation. "My
downloads folder is a mess" and "my week was a mess" are the same sentence
with a different noun.

route_generate.py never emits into this file and route_train.py never reads
it.
"""

AUTOMATION = "automation"
CONVERSATION = "conversation"

# (message, label, hard) — hard marks a row where the two readings are close
# enough that a person might pause. Those are scored separately, because a
# model that clears the easy rows and fails every hard one has learned the
# wrong thing and an aggregate number would hide it.
EXAMPLES: list[tuple[str, str, bool]] = [
    # ---------------------------------------------------------------- chores
    ("empty the trash for me", AUTOMATION, False),
    ("clear my browser cache", AUTOMATION, False),
    ("make a folder called invoices on my desktop", AUTOMATION, False),
    ("close all these safari tabs", AUTOMATION, False),
    ("open spotify and play something quiet", AUTOMATION, False),
    ("turn the volume down a bit", AUTOMATION, False),
    ("take a screenshot of this window", AUTOMATION, False),
    ("rename that file to final draft", AUTOMATION, False),
    ("move these files into a new folder", AUTOMATION, False),
    ("bring up the system settings", AUTOMATION, False),
    ("set the display to dark mode", AUTOMATION, False),
    ("shut chrome down completely", AUTOMATION, False),
    ("find the pdf i downloaded yesterday", AUTOMATION, False),
    ("get roblox up and find my friends", AUTOMATION, False),
    ("put this window on the left half of the screen", AUTOMATION, False),
    ("delete the old installers in downloads", AUTOMATION, False),
    ("mute the audio please", AUTOMATION, False),
    ("show me the hidden files in finder", AUTOMATION, False),
    ("copy that link to my clipboard", AUTOMATION, False),
    ("search my documents for the lease", AUTOMATION, False),

    # ------------------------------------- the machine, complained about
    # The stated rule: an observation about the machine's state implies a
    # fix. These are the rows that rule exists for, and the ones a model
    # trained only on imperatives will miss.
    ("my downloads folder is a mess", AUTOMATION, True),
    ("the trash needs emptying", AUTOMATION, True),
    ("i keep running out of disk space", AUTOMATION, True),
    ("my desktop is covered in screenshots", AUTOMATION, True),
    ("there are about forty tabs open right now", AUTOMATION, True),
    ("this laptop is running really slowly today", AUTOMATION, True),
    ("my screen brightness is way too high", AUTOMATION, True),
    ("the wifi keeps dropping out", AUTOMATION, True),
    ("i have way too many apps running", AUTOMATION, True),
    ("that notification sound is driving me mad", AUTOMATION, True),

    # ------------------------------------------------------------- the user
    ("my week was a mess", CONVERSATION, True),
    ("i had a great day today", CONVERSATION, False),
    ("my sister is called priya", CONVERSATION, False),
    ("i think rust is better than go for this", CONVERSATION, False),
    ("that film was genuinely incredible", CONVERSATION, False),
    ("i am feeling pretty tired this evening", CONVERSATION, False),
    ("my boss keeps changing the requirements", CONVERSATION, True),
    ("the weather has been awful lately", CONVERSATION, False),
    ("i finished reading that book last night", CONVERSATION, False),
    ("i have been learning spanish for a month", CONVERSATION, False),
    ("my flight got delayed again", CONVERSATION, True),
    ("i need to remember to call my mother", CONVERSATION, True),
    ("my cat knocked a plant over", CONVERSATION, False),
    ("work has been really busy this quarter", CONVERSATION, False),
    ("i disagree with that take completely", CONVERSATION, False),
    ("the presentation went better than expected", CONVERSATION, False),
    ("my commute is about an hour each way", CONVERSATION, False),
    ("i grew up near the coast", CONVERSATION, False),
    ("that restaurant was a bit disappointing", CONVERSATION, False),
    ("my brother is visiting next weekend", CONVERSATION, False),

    # --------------------------------------------- statements about software
    # A complaint about a program is not automatically a chore: venting that
    # an app crashes is conversation, asking for it to be dealt with is not.
    ("this app crashes every single time", CONVERSATION, True),
    ("the new update ruined the interface", CONVERSATION, True),
    ("i never liked the redesign of that app", CONVERSATION, False),
    ("slack notifications are the worst thing ever invented", CONVERSATION, True),
    ("quit slack for me", AUTOMATION, False),
    ("restart that app it has frozen", AUTOMATION, True),
    ("the finder window is frozen again", AUTOMATION, True),

    # ------------------------------------------------- messaging and writing
    ("text priya that i am running late", AUTOMATION, False),
    ("email the team about tomorrow", AUTOMATION, False),
    ("draft a note to my landlord", AUTOMATION, True),
    ("i should probably text her back", CONVERSATION, True),
    ("i owe my landlord an email", CONVERSATION, True),

    # -------------------------------------------------------- near-neighbours
    # Same verb, different job. These are the pairs that separate a model
    # that read the sentence from one that matched a keyword.
    ("open the window a bit it is stuffy in here", CONVERSATION, True),
    ("open the settings window", AUTOMATION, False),
    ("clean up my desktop", AUTOMATION, False),
    ("i should clean up my diet", CONVERSATION, True),
    ("close the door behind you", CONVERSATION, True),
    ("close that tab", AUTOMATION, False),

    # Added after the first fit scored 100% here and 73.2% on unseen
    # phrasings. These are the rows that exposed it, so they are dev now:
    # colloquial and phrasal requests, narrative conversation, and the
    # shared-verb seam the templates had never covered.
    ('stick the terminal on my second monitor', AUTOMATION, True),
    ('get rid of everything in my downloads from last year', AUTOMATION, True),
    ('whack the brightness right down', AUTOMATION, True),
    ('pull up my calendar for me', AUTOMATION, True),
    ('shove these receipts into one folder', AUTOMATION, True),
    ('kill whatever is eating all my memory', AUTOMATION, True),
    ('dig out that contract i saved somewhere', AUTOMATION, True),
    ('ping sam and say i will be ten minutes', AUTOMATION, True),
    ('boot up docker would you', AUTOMATION, True),
    ('wipe the safari history', AUTOMATION, True),
    ('my machine sounds like it is about to take off', AUTOMATION, True),
    ('there is no room left on this thing', AUTOMATION, True),
    ('everything is lagging since the update', AUTOMATION, True),
    ('i cannot find that invoice anywhere on here', AUTOMATION, True),
    ('stop the music', AUTOMATION, True),
    ('chuck that file in the bin', AUTOMATION, True),
    ('i want dark mode on', AUTOMATION, True),
    ('show me what is hogging the cpu', AUTOMATION, True),
    ('my knee has been playing up since the marathon', CONVERSATION, True),
    ('i cannot find the motivation to start it', CONVERSATION, True),
    ('she said the same thing last time we spoke', CONVERSATION, True),
    ('that whole situation was handled badly', CONVERSATION, True),
    ('i am thinking of packing it in and moving north', CONVERSATION, True),
    ('the food there was better than the reviews suggested', CONVERSATION, True),
    ('my dad taught me to do it that way', CONVERSATION, True),
    ('nobody warned me it would take this long', CONVERSATION, True),
    ('i have been putting off that conversation for weeks', CONVERSATION, True),
    ('it rained every single day of the holiday', CONVERSATION, True),
    ('he is the best manager i have had', CONVERSATION, True),
    ('i never really got into that band', CONVERSATION, True),
    ('we ended up walking the whole way back', CONVERSATION, True),
    ('i am not convinced that approach scales', CONVERSATION, True),
    ('the traffic on the way in was unbelievable', CONVERSATION, True),
    ('shut the window i am freezing', CONVERSATION, True),
    ('shut down the vpn', AUTOMATION, True),
    ('clear the table before they arrive', CONVERSATION, True),
    ('clear out my old downloads', AUTOMATION, True),
    ('find me a reason to stay', CONVERSATION, True),
    ('find me that email from the bank', AUTOMATION, True),
    ('my inbox is completely out of control', AUTOMATION, True),
    ('my diary is completely out of control', CONVERSATION, True),

    # Promoted from route_test.py after it was scored twice and its errors
    # read. A set you have looked at is a set you have fitted; it measures
    # progress from here, not generalisation.
    ('fire up spotify', AUTOMATION, True),
    ('can you pop open my emails', AUTOMATION, True),
    ('get chrome going', AUTOMATION, True),
    ('where did i put that presentation', AUTOMATION, True),
    ('bin all the screenshots on my desktop', AUTOMATION, True),
    ('drop the volume please', AUTOMATION, True),
    ('i need the wifi back on', AUTOMATION, True),
    ('swap me over to the other desktop', AUTOMATION, True),
    ('put my laptop to sleep', AUTOMATION, True),
    ('grab a screenshot of this for me', AUTOMATION, True),
    ('let dave know i am on my way', AUTOMATION, True),
    ('stick this on mute', AUTOMATION, True),
    ('can you check what version of python is installed', AUTOMATION, True),
    ('zip up that folder for me', AUTOMATION, True),
    ('log me out of slack', AUTOMATION, True),
    ('make the text bigger', AUTOMATION, True),
    ('copy this file over to my usb stick', AUTOMATION, True),
    ('this browser has about a hundred tabs open', AUTOMATION, True),
    ('the disk is nearly full again', AUTOMATION, True),
    ('nothing is responding right now', AUTOMATION, True),
    ('my photos are scattered everywhere on this thing', AUTOMATION, True),
    ('the printer is not showing up', AUTOMATION, True),
    ('i have got three finder windows i do not need', AUTOMATION, True),
    ('i had the strangest dream last night', CONVERSATION, True),
    ('my sister is expecting in the spring', CONVERSATION, True),
    ('the film dragged in the middle', CONVERSATION, True),
    ('i cannot stand how he talks to people', CONVERSATION, True),
    ('we used to go there every summer', CONVERSATION, True),
    ('i am dreading monday honestly', CONVERSATION, True),
    ('the coffee at that place is unreal', CONVERSATION, True),
    ('she has been distant since the argument', CONVERSATION, True),
    ('i pulled a muscle at the gym', CONVERSATION, True),
    ('the garden has completely overgrown', CONVERSATION, True),
    ('i am saving up for a proper holiday', CONVERSATION, True),
    ('nobody told me the deadline moved', CONVERSATION, True),
    ('he apologised eventually', CONVERSATION, True),
    ('that book took me three months', CONVERSATION, True),
    ('the kids were up half the night', CONVERSATION, True),
    ('i think i am coming down with something', CONVERSATION, True),
    ('my commute is brutal in the winter', CONVERSATION, True),
    ('i have never been good at chess', CONVERSATION, True),
    ('the neighbours are having another party', CONVERSATION, True),
    ("it is my mum's birthday on thursday", CONVERSATION, True),
    ('close the door it is loud out there', CONVERSATION, True),
    ('close down all these programs', AUTOMATION, True),
    ('open a bottle for the guests', CONVERSATION, True),
    ('open my bank statement', AUTOMATION, True),
    ('clean up the kitchen before bed', CONVERSATION, True),
    ('clean up this desktop it is chaos', AUTOMATION, True),
    ('my desk is an absolute state', CONVERSATION, True),
    ('my desktop is an absolute state', AUTOMATION, True),
    ('turn the heating up', CONVERSATION, True),
    ('turn the volume up', AUTOMATION, True),
    ('i need to back up a second', CONVERSATION, True),
    ('i need to back up my files', AUTOMATION, True),
    ('sort the recycling out', CONVERSATION, True),
    ('sort these files by date', AUTOMATION, True),
    ('my head is full', CONVERSATION, True),
    ('my hard drive is full', AUTOMATION, True),
]
