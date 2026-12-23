# Decisions

This folder holds the architecture decision records (ADRs) of this
project. Each ADR records one decision, with its context and its
consequences. Maintainers read them to learn why the project works this
way. Write an ADR when a choice is expensive to reverse.

## Change an accepted ADR

Do not edit the body of an accepted ADR. To change the decision, add an
amendment to the ADR, or write a new ADR that supersedes it. The
exceptions are in [Administrative changes](#administrative-changes).

Write a new ADR that supersedes the old one when one of these is true:

1. The title of the ADR no longer states the decision.
2. The change picks an option that the ADR rejected (a "Rejected:" item
   in its Notes), or drops the option that its Decision section chose. An
   option is a whole answer to the problem in the Context, not a detail of
   how the answer is done, such as one item of a list.
3. The problem in the Context of the ADR is a different problem now.
4. With the amendments, a reader can no longer follow the body: together
   they replace most of the Decision section, or a third amendment
   replaces the same part of the body (one numbered item, one list item or
   one paragraph).

When none of these is true, add an amendment. An amendment can add a
detail that the decision left open, record a rename that keeps the rule,
record that a planned part is built, or replace a detail of how the
decision is done. When you are not sure, write a new ADR.

When you write a new ADR that supersedes the old one, in the same commit
set the Status of the old ADR to `superseded by` and a link to the new
ADR, and add "Supersedes" and a link to the old ADR to the Notes of the
new ADR. Do not change other text of the old ADR.

When a new ADR changes one part of an older ADR and the older decision
stays, add an amendment to the older ADR that links the new ADR and names
the part that changed. In the Notes of the new ADR, add "Related to" and
a link to the older ADR.

## Write an amendment

Add each amendment at the end of the Amendments section of the ADR. Start
it with an H3 heading that gives its date and a short title, then a line
that names its author and its approver:

```markdown
### 2027-03-15 - The cache expires after one hour

**Author**: Robin Doe · **Approved by**: Kim Roe
```

- The author is the person who wrote the amendment, or who asked an agent
  to write it.
- The approver is a person on the Decision-Makers line of the ADR at the
  date of the amendment. When the author is also the approver, name the
  person on both sides.
- When the amendment replaces text of the body, quote the text that it
  replaces. A reader of the body then knows which part is no longer true.
- When the amendment reverses an earlier amendment, name that amendment.

An amendment has the same authority as the ADR. Where an amendment and the
body disagree, the amendment wins. Where two amendments disagree, the
later one wins.

## Administrative changes

You can edit an accepted ADR without an amendment, and edit many ADRs in
one change, only for these three reasons:

- **A fix that keeps the meaning**: a typo, a broken link, or a path that
  moved.
- **A change of Decision-Makers**: when a person leaves the work,
  replace that person on the Decision-Makers line with the people who
  now own the decision. When a person joins the owners and nobody
  leaves, add that person to the line. The line names the current
  owners. Do not change the Author or Approved by line of an amendment:
  that line records who did the work at that date.
- **A format change that this README asks for**, which keeps the meaning.

One other edit needs no amendment: the Status change of a superseded ADR,
in [Change an accepted ADR](#change-an-accepted-adr).

Make each administrative change in its own commit, and give the reason in
the commit message. Do not put a change to a decision in the same commit.

- [ADR-0001: Switch models only through explicit owner channels](0001-switch-models-only-through-owner-channels.md)
- [ADR-0002: Apply model switches at the next model boundary](0002-apply-model-switches-at-the-next-model-boundary.md)
- [ADR-0003: Re-derive budgets on switch and keep CLI overrides launch-scoped](0003-re-derive-budgets-on-switch-keep-cli-overrides-launch-scoped.md)
- [ADR-0004: Inspection checks are fail-open tripwires, not boundaries](0004-inspection-checks-are-fail-open-tripwires.md)
- [ADR-0005: Search and grep use a Go walk with RE2](0005-search-and-grep-use-a-go-walk-with-re2.md)
