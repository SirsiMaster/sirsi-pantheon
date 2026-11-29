Fix the Ma'at whole-app updater's release identity check so a signed helper
reporting `vX.Y.Z` matches the exact selected `X.Y.Z` package tag without
weakening helper identity checks or changing the canonical staged release.
