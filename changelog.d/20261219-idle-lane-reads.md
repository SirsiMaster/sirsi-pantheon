fix(router): an idle wake loop reads the live thread list once per five minutes, not once a minute — the attended probe behind its published hold label is memoized (dispatch gates still read live).
