"""Build or grade the macOS arm64 closed runtime package."""

from package_runtime import MACOS, main

if __name__ == "__main__":
    raise SystemExit(main(MACOS))
