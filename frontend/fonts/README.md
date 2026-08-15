# Bundled fonts

Every `.otf` / `.ttf` / `.ttc` file in this directory is registered with Qt at
start-up by `aether.ui.theme.load_bundled_fonts()`.

Aether's type is set in **Anthropic Serif**. That face is not installed on most
machines and is not redistributable, so it is not checked in here. Drop the
font files into this directory and Aether picks them up on the next launch —
nothing else needs to change.

Until then the UI falls back through the closest system serifs, in this order:

1. `Anthropic Serif`
2. `Tiempos Text`
3. `Charter` — the usual match on macOS
4. `Iowan Old Style`
5. `Palatino`
6. `Georgia`
7. `Times New Roman`

The resolved family is logged on every launch.
