# CircleCI orb (Quelor)

Orb source for leasing a shared Quelor budget from CircleCI jobs, then
settling when the job finishes. Pair with a running `quelord` and the
`quelor lease acquire|renew|settle` CLI.

Publishing to the CircleCI orb registry is a maintainer step after merge.
Until then, pack and validate from this tree:


