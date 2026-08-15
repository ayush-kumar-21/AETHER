/// What Aether can be asked to do, as a list you can look at.
///
/// Nothing in the backend enumerates this. The wire protocol
/// (`backend/protocol/protocol.go`) carries one live event at a time and has no
/// capability list in it; the Go side's "skills" are two concrete functions
/// (`backend/skills/messaging.go`) reached through a planner that matches on
/// verbs. So this is hand-authored — but not invented. Every [Skill.prefill]
/// below is a verb the backend already routes on:
///
/// * `text` / `email` — `msgintent.go`'s `textVerb` / `mailVerb`, the two
///   channels it knows.
/// * `google` — `planner.go`'s `reWebSearch`. Opens a browser and runs the
///   search there — a different thing from the next one.
/// * `open` — `planner.go`'s `reOpen`.
/// * `search the web for` — `conversation.go`'s `wantsWebSearchRE`. Stays in
///   the chat: an in-line answer grounded in live web results, with sources,
///   rather than a browser tab. This is the *only* deterministic way to ask
///   for that — ordinary chat answers from the model's own knowledge and
///   never spends the latency on a search nobody asked for.
///
/// If a verb here stops matching over there, the card silently becomes a
/// sentence the backend has to guess at rather than one it recognises, which
/// is the one way this list can rot.
library;

import 'package:flutter/material.dart';

@immutable
class Skill {
  const Skill({
    required this.icon,
    required this.title,
    required this.description,
    required this.prefill,
  });

  final IconData icon;
  final String title;
  final String description;

  /// The opening words of a task, dropped into the command bar for the user to
  /// finish. Empty means "just give me the empty field".
  ///
  /// Deliberately a sentence fragment rather than a form. `msgintent.go` parses
  /// free-form phrasing already — "text Priya saying I'm running late" — so
  /// splitting recipient and body into separate fields here would mean
  /// re-deriving that grammar client-side to put it back together again.
  final String prefill;
}

const List<Skill> kSkills = <Skill>[
  Skill(
    icon: Icons.sms_outlined,
    title: 'Send a Message',
    description: 'Text someone through Messages, by name from your contacts.',
    prefill: 'text ',
  ),
  Skill(
    icon: Icons.mail_outline,
    title: 'Send an Email',
    description: 'Compose and send through Mail, subject and all.',
    prefill: 'email ',
  ),
  Skill(
    icon: Icons.travel_explore,
    title: 'Search the Web',
    description: 'Look something up and get an answer with its sources.',
    prefill: 'google ',
  ),
  Skill(
    icon: Icons.bolt_outlined,
    title: 'Open or Automate',
    description: 'Launch an app, then click and type your way through it.',
    prefill: 'open ',
  ),
  Skill(
    icon: Icons.fact_check_outlined,
    title: 'Ask Aether (Web search)',
    description: 'Get an answer grounded in live web results, with sources.',
    prefill: 'search the web for ',
  ),
  Skill(
    icon: Icons.chat_bubble_outline,
    title: 'Friendly Chat',
    description: 'Just talk — no sources, no searching. Like chatting with a friend.',
    prefill: '',
  ),
];
