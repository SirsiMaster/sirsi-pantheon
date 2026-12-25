### Fixed
- The run supervisor no longer borrows a leftover booking that ends before the run's time budget: it asks for its own, and borrows only if none is granted. Before, such a run was stopped after about four minutes. A borrowed run that stops this way now says the booking was borrowed and not renewed.
