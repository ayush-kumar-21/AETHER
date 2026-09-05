"""The seven conversational intents.

The order here is load-bearing: it is the `iota` order of `Intent` in
backend/classifier/classifier.go, and the exported model's per-class weight
rows are indexed by it. Reordering this list silently remaps every prediction.
"""

GENERAL_CHAT = "general_chat"
WELLBEING = "wellbeing"
CAPABILITIES = "capabilities"
IDENTITY = "identity"
ACKNOWLEDGEMENT = "acknowledgement"
FAREWELL = "farewell"
GREETING = "greeting"

INTENTS = [
    GENERAL_CHAT,
    WELLBEING,
    CAPABILITIES,
    IDENTITY,
    ACKNOWLEDGEMENT,
    FAREWELL,
    GREETING,
]

INDEX = {name: i for i, name in enumerate(INTENTS)}
