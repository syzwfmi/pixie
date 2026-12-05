"""Накладывает вендорные патчи pixie.

`go mod tidy && go mod vendor` затирает ручные правки в vendor/ — после каждого
такого прогона запустить из корня репозитория:

    python patches/apply.py            # скопировать патчи
    python patches/apply.py --check    # только проверить, наложены ли

Смысл патчей описан в README.md, раздел «Вендорные патчи».
"""

import filecmp
import os
import shutil
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
SRC = os.path.join(ROOT, "patches", "vendor")
DST = os.path.join(ROOT, "vendor")


def files():
    for base, _, names in os.walk(SRC):
        for name in sorted(names):
            if name.endswith(".go"):
                full = os.path.join(base, name)
                yield full, os.path.join(DST, os.path.relpath(full, SRC))


def main():
    check_only = "--check" in sys.argv[1:]
    pending, same, missing = [], 0, []

    for src, dst in files():
        if not os.path.exists(dst):
            missing.append(dst)
            continue
        if filecmp.cmp(src, dst, shallow=False):
            same += 1
            continue
        pending.append(dst)

    for path in missing:
        print("MISSING  ", os.path.relpath(path, ROOT))
    for path in pending:
        print("PATCHED  ", os.path.relpath(path, ROOT))

    if check_only:
        print("\n%d patched, %d already applied, %d missing" % (len(pending), same, len(missing)))
        return 0 if not missing else 1

    for src, dst in files():
        os.makedirs(os.path.dirname(dst), exist_ok=True)
        shutil.copyfile(src, dst)

    print("\ncopied %d patched files over vendor/" % len(pending))
    return 0


if __name__ == "__main__":
    sys.exit(main())
