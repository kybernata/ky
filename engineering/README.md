# Engineering documentation

This folder holds the design documents of this project. Engineers and
maintainers read them to learn what the project does, how it works, and
why. Each layer has its own folder, and the README in each folder lists
its pages.

## Layers

- [Decisions](decisions/)
- [Product](product/)
- [Architecture](architecture/)
- [Specs](specs/)
- [Reference](reference/)
- [Implementation](implementation/)
- [Other files](other/)

## Authority order

When two documents conflict, the higher one wins. Change the lower one
to agree with it.

1. Decisions: the accepted ADRs and their amendments. To change one,
   follow [Change an accepted ADR](decisions/README.md#change-an-accepted-adr).
2. Product
3. Architecture
4. Specs
5. Reference
6. Implementation
7. The user track, below all of engineering. It is a view of these
   documents, so in a conflict the user page is wrong.
