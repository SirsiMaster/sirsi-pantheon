Cloud Run traffic cleanup and rollback accept omitted/null percentages as zero
for entries with valid revision identities, while still requiring a single
explicit 100% serving target and preserving version-bound compare-and-set
updates. This repairs post-promotion tag cleanup when Cloud Run omits a zero
allocation; synthetic controls cover stage, tag removal, and rollback.
