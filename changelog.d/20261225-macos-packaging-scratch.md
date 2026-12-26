- macOS app builds remove their isolated Go cache after compilation. Final DMG verification removes its empty mount directory after detaching.

  Refs: Makefile, macapp/build-app.sh, scripts/build-dmg.sh, scripts/PACKAGING.md.
