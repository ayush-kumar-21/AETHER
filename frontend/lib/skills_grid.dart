/// App mode: everything Aether can do, laid out as cards.
///
/// Browse-only by design. A card does not run anything — it hands the opening
/// words of a task to the command bar and gets out of the way, so there is
/// exactly one place a task can be submitted from and one state machine
/// tracking it.
library;

import 'package:flutter/material.dart';

import 'panel.dart';
import 'skills.dart';
import 'theme.dart';

class SkillsGrid extends StatelessWidget {
  const SkillsGrid({
    super.key,
    required this.scheme,
    required this.onPick,
    required this.onClose,
  });

  final Scheme scheme;

  /// Called with the chosen skill. The shell prefills the bar and switches back.
  final ValueChanged<Skill> onPick;

  /// Return to the command bar without picking anything.
  final VoidCallback onClose;

  @override
  Widget build(BuildContext context) {
    return Panel(
      scheme: scheme,
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: <Widget>[
          _header(),
          Divider(height: 1, thickness: 1, color: scheme.divider),
          Expanded(
            child: GridView.builder(
              padding: const EdgeInsets.all(kSpaceLg),
              gridDelegate: const SliverGridDelegateWithMaxCrossAxisExtent(
                maxCrossAxisExtent: 380,
                // Fits a two-line description, which is the cap enforced below.
                mainAxisExtent: 146,
                crossAxisSpacing: kSpaceMd,
                mainAxisSpacing: kSpaceMd,
              ),
              itemCount: kSkills.length,
              itemBuilder: (BuildContext context, int i) => _SkillCard(
                scheme: scheme,
                skill: kSkills[i],
                onTap: () => onPick(kSkills[i]),
              ),
            ),
          ),
        ],
      ),
    );
  }

  Widget _header() {
    return Padding(
      padding: const EdgeInsets.fromLTRB(kSpaceLg, kSpaceMd, kSpaceMd, kSpaceMd),
      child: Row(
        children: <Widget>[
          Container(
            width: 8,
            height: 8,
            decoration: BoxDecoration(
              color: scheme.highlight,
              shape: BoxShape.circle,
            ),
          ),
          const SizedBox(width: kSpaceSm + kSpaceXs),
          Text(
            'Aether',
            style: serif(19, weight: FontWeight.w600, color: scheme.ink),
          ),
          const SizedBox(width: kSpaceSm + kSpaceXs),
          Text(
            'Pick a skill, or just start typing.',
            style: serif(12.5, color: scheme.hint),
          ),
          const Spacer(),
          IconButton(
            onPressed: onClose,
            icon: const Icon(Icons.close_fullscreen, size: 16),
            color: scheme.inkDim,
            tooltip: 'Back to the command bar',
            splashRadius: 18,
          ),
        ],
      ),
    );
  }
}

class _SkillCard extends StatefulWidget {
  const _SkillCard({
    required this.scheme,
    required this.skill,
    required this.onTap,
  });

  final Scheme scheme;
  final Skill skill;
  final VoidCallback onTap;

  @override
  State<_SkillCard> createState() => _SkillCardState();
}

class _SkillCardState extends State<_SkillCard> {
  bool _hovered = false;

  @override
  Widget build(BuildContext context) {
    final Scheme scheme = widget.scheme;
    final Skill skill = widget.skill;

    return MouseRegion(
      cursor: SystemMouseCursors.click,
      onEnter: (_) => setState(() => _hovered = true),
      onExit: (_) => setState(() => _hovered = false),
      child: GestureDetector(
        onTap: widget.onTap,
        child: AnimatedContainer(
          duration: const Duration(milliseconds: 120),
          padding: const EdgeInsets.all(kSpaceMd),
          decoration: BoxDecoration(
            color: _hovered ? scheme.cardHover : scheme.cardFill,
            borderRadius: BorderRadius.circular(kRadiusCard),
            border: Border.all(
              color: _hovered ? scheme.highlight : scheme.cardBorder,
            ),
          ),
          child: Row(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: <Widget>[
              Container(
                width: 38,
                height: 38,
                decoration: BoxDecoration(
                  color: fade(scheme.highlight, 0.14),
                  borderRadius: BorderRadius.circular(kSpaceSm),
                ),
                child: Icon(skill.icon, size: 20, color: scheme.highlight),
              ),
              const SizedBox(width: kSpaceMd),
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: <Widget>[
                    Text(
                      skill.title,
                      style: serif(15, weight: FontWeight.w600, color: scheme.ink),
                    ),
                    const SizedBox(height: kSpaceXs),
                    Text(
                      skill.description,
                      // The card is a fixed height, so an over-long description
                      // is clipped rather than allowed to overflow the grid
                      // cell — a striped overflow banner is worse than an
                      // ellipsis, and the title carries the meaning anyway.
                      maxLines: 2,
                      overflow: TextOverflow.ellipsis,
                      style: serif(12.5, color: scheme.inkDim, height: 1.42),
                    ),
                    const SizedBox(height: kSpaceSm),
                    Text(
                      'Use  →',
                      style: serif(
                        12,
                        weight: FontWeight.w600,
                        letterSpacing: 12 * 0.02,
                        color: _hovered ? scheme.highlight : scheme.hint,
                      ),
                    ),
                  ],
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}
