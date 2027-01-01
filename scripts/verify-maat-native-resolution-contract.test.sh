#!/usr/bin/env bash
# Closed source fixtures only: no browser, server, model, credentials or service.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
fixture=$(mktemp -d "${TMPDIR:-/tmp}/ssa-maat-projection-guard.XXXXXXXX")
trap 'rm -rf "$fixture"' EXIT
paths=$(sed -n 's/^[a-zA-Z][a-zA-Z0-9_]*="\$root\/\([^"]*\)"$/\1/p' "$ROOT/scripts/verify-maat-native-resolution-contract.sh")
refresh() {
  mkdir -p "$fixture/scripts"
  cp "$ROOT/scripts/verify-maat-native-resolution-contract.sh" "$fixture/scripts/"
  while IFS= read -r relative; do
    case "$relative" in ''|/*|*..*) echo 'invalid source fixture path' >&2; exit 1;; esac
    mkdir -p "$fixture/$(dirname "$relative")"
    cp "$ROOT/$relative" "$fixture/$relative"
  done <<< "$paths"
}
refresh
bash "$fixture/scripts/verify-maat-native-resolution-contract.sh" > "$fixture/baseline.log" 2>&1
grep -Fq "Ma'at native resolution contract: pass" "$fixture/baseline.log"
echo 'PASS exact canonical module and mounted/served host'
negative() {
  local label="$1" path="$2" needle="$3" diagnostic="$4"
  refresh
  NEEDLE="$needle" perl -0pi -e 's/\Q$ENV{NEEDLE}\E//g' "$fixture/$path"
  if grep -Fq "$needle" "$fixture/$path"; then echo "mutation failed: $label" >&2; exit 1; fi
  if bash "$fixture/scripts/verify-maat-native-resolution-contract.sh" > "$fixture/negative.log" 2>&1; then
    echo "guard accepted missing $label" >&2; exit 1
  else
    test "$?" = 1
  fi
  grep -Fq "$diagnostic" "$fixture/negative.log"
  echo "PASS rejects missing $label"
}
negative_once() {
  local label="$1" path="$2" needle="$3" diagnostic="$4"
  refresh
  NEEDLE="$needle" perl -0pi -e 's/\Q$ENV{NEEDLE}\E//' "$fixture/$path"
  if bash "$fixture/scripts/verify-maat-native-resolution-contract.sh" > "$fixture/negative-once.log" 2>&1; then
    echo "guard accepted missing $label" >&2; exit 1
  else
    test "$?" = 1
  fi
  grep -Fq "$diagnostic" "$fixture/negative-once.log"
  echo "PASS rejects missing $label"
}
negative_comment_decoy() {
  local label="$1" path="$2" needle="$3" diagnostic="$4"
  refresh
  NEEDLE="$needle" perl -0pi -e 's/\Q$ENV{NEEDLE}\E/\/\/ $ENV{NEEDLE}/' "$fixture/$path"
  if bash "$fixture/scripts/verify-maat-native-resolution-contract.sh" > "$fixture/comment-decoy.log" 2>&1; then
    echo "guard accepted comment-only $label" >&2; exit 1
  else
    test "$?" = 1
  fi
  grep -Fq "$diagnostic" "$fixture/comment-decoy.log"
  echo "PASS rejects comment-only $label"
}
negative_replacement() {
  local label="$1" path="$2" needle="$3" replacement="$4" diagnostic="$5"
  refresh
  grep -Fq "$needle" "$fixture/$path" || { echo "mutation target missing: $label" >&2; exit 1; }
  NEEDLE="$needle" REPLACEMENT="$replacement" perl -0pi -e 's/\Q$ENV{NEEDLE}\E/$ENV{REPLACEMENT}/g' "$fixture/$path"
  if bash "$fixture/scripts/verify-maat-native-resolution-contract.sh" > "$fixture/replacement.log" 2>&1; then
    echo "guard accepted missing $label" >&2; exit 1
  else
    test "$?" = 1
  fi
  grep -Fq "$diagnostic" "$fixture/replacement.log"
  echo "PASS rejects missing $label"
}
negative_replacement_nth() {
  local label="$1" path="$2" needle="$3" replacement="$4" occurrence="$5" diagnostic="$6"
  refresh
  cp "$fixture/$path" "$fixture/before-mutation"
  NEEDLE="$needle" REPLACEMENT="$replacement" OCCURRENCE="$occurrence" perl -0pi -e \
    'BEGIN { $n = 0 } s/\Q$ENV{NEEDLE}\E/++$n == $ENV{OCCURRENCE} ? $ENV{REPLACEMENT} : $&/ge' "$fixture/$path"
  if cmp -s "$fixture/before-mutation" "$fixture/$path"; then echo "mutation target missing: $label" >&2; exit 1; fi
  if bash "$fixture/scripts/verify-maat-native-resolution-contract.sh" > "$fixture/replacement-nth.log" 2>&1; then
    echo "guard accepted missing $label" >&2; exit 1
  else
    test "$?" = 1
  fi
  grep -Fq "$diagnostic" "$fixture/replacement-nth.log"
  echo "PASS rejects missing $label"
}
negative page-load internal/dashboard/pages.go '<script src="/assets/maat-history.js"></script>' 'history mount missing'
negative mount internal/dashboard/pages.go 'window.MaatHistoryUI.mount(T)' 'history mount missing'
negative embed internal/dashboard/ui.go '//go:embed ui/index.html ui/app.css ui/app.js ui/maat-history.js' 'history serving missing'
negative route internal/dashboard/ui.go 'case "/assets/maat-history.js":' 'history serving missing'
negative served-file internal/dashboard/ui.go 's.serveEmbedded(w, "ui/maat-history.js", "application/javascript; charset=utf-8")' 'history serving missing'
negative next-step internal/dashboard/ui/maat-history.js 'prescribed next step' 'recovery guidance projection missing'
negative floor internal/dashboard/ui/maat-history.js 'deterministic floor' 'System One floor projection missing'
negative recovery-level internal/dashboard/ui/maat-history.js 'recovery level' 'three-level recovery projection missing'
negative approved-handoff macapp/Sources/SirsiMenubar/Views.swift 'guard approved(repairArgs), livenessMemoryCurrent else {' 'repair review approval handoff missing'
negative confirmed-memory-fence macapp/Sources/SirsiMenubar/Views.swift 'if approved(repairArgs), livenessMemoryCurrent { executeReviewedFix = true }' 'repair review approval handoff missing'
negative_replacement handoff-finding-approval macapp/Sources/SirsiMenubar/Views.swift 'guard approved(repairArgs), livenessMemoryCurrent else {' 'guard livenessMemoryCurrent else {' 'repair review approval handoff missing'
negative_replacement handoff-memory-fence macapp/Sources/SirsiMenubar/Views.swift 'guard approved(repairArgs), livenessMemoryCurrent else {' 'guard approved(repairArgs) else {' 'repair review approval handoff missing'
negative_replacement_nth first-handoff-memory-only macapp/Sources/SirsiMenubar/Views.swift 'guard approved(repairArgs), livenessMemoryCurrent else {' 'guard approved(repairArgs) else {' 1 'repair review approval handoff missing'
negative_replacement_nth second-handoff-memory-only macapp/Sources/SirsiMenubar/Views.swift 'guard approved(repairArgs), livenessMemoryCurrent else {' 'guard approved(repairArgs) else {' 2 'repair review approval handoff missing'
negative_replacement_nth first-handoff-approval-only macapp/Sources/SirsiMenubar/Views.swift 'guard approved(repairArgs), livenessMemoryCurrent else {' 'guard livenessMemoryCurrent else {' 1 'repair review approval handoff missing'
negative_replacement_nth second-handoff-approval-only macapp/Sources/SirsiMenubar/Views.swift 'guard approved(repairArgs), livenessMemoryCurrent else {' 'guard livenessMemoryCurrent else {' 2 'repair review approval handoff missing'
negative_replacement_nth first-handoff-comment-decoy macapp/Sources/SirsiMenubar/Views.swift 'guard approved(repairArgs), livenessMemoryCurrent else {' '// guard approved(repairArgs), livenessMemoryCurrent else {' 1 'repair review approval handoff missing'
negative_replacement_nth second-handoff-comment-decoy macapp/Sources/SirsiMenubar/Views.swift 'guard approved(repairArgs), livenessMemoryCurrent else {' '// guard approved(repairArgs), livenessMemoryCurrent else {' 2 'repair review approval handoff missing'
negative_replacement_nth first-handoff-block-comment macapp/Sources/SirsiMenubar/Views.swift 'guard approved(repairArgs), livenessMemoryCurrent else {' $'/*\nguard approved(repairArgs), livenessMemoryCurrent else {\n*/' 1 'repair review approval handoff missing'
negative_replacement_nth second-handoff-block-comment macapp/Sources/SirsiMenubar/Views.swift 'guard approved(repairArgs), livenessMemoryCurrent else {' $'/*\nguard approved(repairArgs), livenessMemoryCurrent else {\n*/' 2 'repair review approval handoff missing'
negative_replacement confirmation-finding-approval macapp/Sources/SirsiMenubar/Views.swift 'if approved(repairArgs), livenessMemoryCurrent { executeReviewedFix = true }' 'if livenessMemoryCurrent { executeReviewedFix = true }' 'repair review approval handoff missing'
negative_replacement confirmation-memory-fence macapp/Sources/SirsiMenubar/Views.swift 'if approved(repairArgs), livenessMemoryCurrent { executeReviewedFix = true }' 'if approved(repairArgs) { executeReviewedFix = true }' 'repair review approval handoff missing'
negative atomic-result-state macapp/Sources/SirsiMenubar/Views.swift '@State private var presentedRepair: DiagnosticRepairPresentation?' 'native atomic repair result approval/payload/authorizer missing'
negative atomic-result-item-binding macapp/Sources/SirsiMenubar/Views.swift '.modifier(DiagnosticRepairResultSheet(item: $presentedRepair) { presentation in' 'native atomic repair result approval/payload/authorizer missing'
negative typed-frozen-item-handoff macapp/Sources/SirsiMenubar/Views.swift 'presentedRepair = DiagnosticRepairPresentation(approval: frozen, route: .typed)' 'repair review approval handoff missing'
negative legacy-frozen-item-handoff macapp/Sources/SirsiMenubar/Views.swift 'presentedRepair = DiagnosticRepairPresentation(approval: frozen, route: .legacy)' 'native legacy repair review dismissal/consent guard missing'
negative frozen-presentation-payload macapp/Sources/SirsiMenubar/Views.swift 'args: frozen.args' 'native atomic repair result approval/payload/authorizer missing'
negative typed-frozen-launch-authorizer macapp/Sources/SirsiMenubar/Views.swift 'return approved(repairArgs, using: frozen) && livenessMemoryCurrent' 'repair review approval handoff missing'
negative_replacement launch-finding-approval macapp/Sources/SirsiMenubar/Views.swift 'return approved(repairArgs, using: frozen) && livenessMemoryCurrent' 'return livenessMemoryCurrent' 'repair review approval handoff missing'
negative_replacement launch-memory-fence macapp/Sources/SirsiMenubar/Views.swift 'return approved(repairArgs, using: frozen) && livenessMemoryCurrent' 'return approved(repairArgs, using: frozen)' 'repair review approval handoff missing'
negative_replacement launch-or-true-bypass macapp/Sources/SirsiMenubar/Views.swift 'return approved(repairArgs, using: frozen) && livenessMemoryCurrent' 'return approved(repairArgs, using: frozen) && livenessMemoryCurrent || true' 'repair review approval handoff missing'
negative_comment_decoy launch-comment-decoy macapp/Sources/SirsiMenubar/Views.swift 'return approved(repairArgs, using: frozen) && livenessMemoryCurrent' 'repair review approval handoff missing'
negative_replacement launch-block-comment macapp/Sources/SirsiMenubar/Views.swift 'return approved(repairArgs, using: frozen) && livenessMemoryCurrent' $'/*\nreturn approved(repairArgs, using: frozen) && livenessMemoryCurrent\n*/' 'repair review approval handoff missing'
negative legacy-frozen-launch-authorizer macapp/Sources/SirsiMenubar/Views.swift 'legacyNativeRepairArgs.map { approved($0, using: frozen) } ?? false' 'native atomic repair result approval/payload/authorizer missing'
negative item-sheet-binding-payload macapp/Sources/SirsiMenubar/ActionReviewSheet.swift '@Binding var item: DiagnosticRepairPresentation?' 'review scope or persistent controls missing'
negative item-sheet-content-payload macapp/Sources/SirsiMenubar/ActionReviewSheet.swift 'let content: (DiagnosticRepairPresentation) -> SheetContent' 'review scope or persistent controls missing'
negative item-sheet-modifier macapp/Sources/SirsiMenubar/ActionReviewSheet.swift 'base.sheet(item: $item, content: content)' 'review scope or persistent controls missing'
negative presentation-item-identity macapp/Sources/SirsiMenubar/RemediationExecution.swift 'let id = UUID()' 'frozen native repair presentation identity/payload missing'
negative presentation-approval-payload macapp/Sources/SirsiMenubar/RemediationExecution.swift 'let approval: DiagnosticRepairApproval' 'frozen native repair presentation identity/payload missing'
negative presentation-route-payload macapp/Sources/SirsiMenubar/RemediationExecution.swift 'let route: Route' 'frozen native repair presentation identity/payload missing'
negative legacy-dismissal-guard macapp/Sources/SirsiMenubar/Views.swift 'guard let args = legacyNativeRepairArgs, approved(args) else {' 'native legacy repair review dismissal/consent guard missing'
negative launch-authorizer macapp/Sources/SirsiMenubar/Views.swift 'authorizeExecution: authorize' 'native atomic repair result approval/payload/authorizer missing'
negative_once typed-preview-item-handoff macapp/Sources/SirsiMenubar/Views.swift 'presentedRepair = DiagnosticRepairPresentation(approval: frozen, route: .typed)' 'typed frozen handoff missing from preview or confirmed route'
negative_once legacy-confirmed-item-handoff macapp/Sources/SirsiMenubar/Views.swift 'presentedRepair = DiagnosticRepairPresentation(approval: frozen, route: .legacy)' 'legacy frozen handoff missing from preview or confirmed route'
negative_comment_decoy item-sheet-binding-comment macapp/Sources/SirsiMenubar/Views.swift '.modifier(DiagnosticRepairResultSheet(item: $presentedRepair) { presentation in' 'native atomic repair result approval/payload/authorizer missing'
negative reviewed-scope macapp/Sources/SirsiMenubar/Views.swift 'var scope = actionReviewScope(arguments: frozen.args, directory: frozen.directory)' 'repair review approval handoff missing'
negative reviewed-scope-handoff macapp/Sources/SirsiMenubar/Views.swift 'scope: reviewScope ?? "No current reviewed command is available."' 'repair review approval handoff missing'
negative exact-json-argv macapp/Sources/SirsiMenubar/ActionReviewSheet.swift 'JSONEncoder().encode(arguments)' 'review scope or persistent controls missing'
negative cancel-control macapp/Sources/SirsiMenubar/ActionReviewSheet.swift 'Button("Cancel", action: cancel).keyboardShortcut(.cancelAction)' 'review scope or persistent controls missing'
negative confirm-control macapp/Sources/SirsiMenubar/ActionReviewSheet.swift 'Button(confirmLabel, action: confirm)' 'review scope or persistent controls missing'
negative casebook-typed-navigation-route macapp/Sources/SirsiMenubar/Views.swift 'caseSelection: MaatCaseSelection.recorded(from: result),' "native Ma'at typed Casebook review handoff missing"
negative casebook-browse-fallback macapp/Sources/SirsiMenubar/Views.swift 'selectionFallbackMessage: MaatCaseSelection.fallbackMessage(for: result)' "native Ma'at Casebook browse fallback guidance missing"
negative review-body-scope macapp/Sources/SirsiMenubar/ActionReviewSheet.swift 'Text(scope).sirsiFont(.callout, design: .monospaced)' 'repair review scope or persistent controls missing'
negative review-body-detail macapp/Sources/SirsiMenubar/ActionReviewSheet.swift 'Text(detail).sirsiFont(.body)' 'repair review scope or persistent controls missing'
negative casebook-review-callsite macapp/Sources/SirsiMenubar/MaatCasebookView.swift 'ActionReviewSheet(title: confirmationTitle,' 'Casebook action review wiring missing'
negative casebook-review-detail macapp/Sources/SirsiMenubar/MaatCasebookView.swift 'detail: confirmationMessage,' 'Casebook action review wiring missing'
negative casebook-review-scope-binding macapp/Sources/SirsiMenubar/MaatCasebookView.swift 'scope: confirmationScope,' 'Casebook action review wiring missing'
negative casebook-evidence-conclusion-scope macapp/Sources/SirsiMenubar/MaatCasebookView.swift 'var scope = "Case: \(entry.id)\n\nEvidence: \(entry.evidence)\n\nOwner conclusion: \(conclusion.isEmpty ? "Not supplied" : conclusion)"' 'Casebook action review wiring missing'
# Display wording is not consent. Keep the actual handoff/scope/control
# assertions while allowing a harmless title change in the source fixture.
refresh
perl -0pi -e 's/Review system repair/Inspect managed action/g' "$fixture/macapp/Sources/SirsiMenubar/Views.swift"
bash "$fixture/scripts/verify-maat-native-resolution-contract.sh" > "$fixture/heading.log" 2>&1
grep -Fq "Ma'at native resolution contract: pass" "$fixture/heading.log"
echo 'PASS accepts display heading changes with consent and scope intact'
echo 'PASS two positives and fifty-eight causal projection/host/serving/review negatives'
