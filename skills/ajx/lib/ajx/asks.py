"""Which lines of validate and doctor need the person's OK before a console starts anything. (Go: internal/util/asks.go.)"""
import os
import re

ENV = "AJX_ASKS"   # set by a console for the checks that it runs: they name on standard error each line made with first
_MARK = "AJX-ASKS "
_TELLS = bool(os.environ.pop(ENV, ""))   # no command that ajx starts gets the variable


def first(line):
    """Marks a line that says that an attempt can overwrite, delete, empty, change or stop something of the person's: a
    console starts nothing before the person accepts it. The line itself stays as it is. A line about doubt or quality gets
    no mark. Each line that validate and doctor print is of one kind or the other: tests/fixtures/asks_first.json."""
    if _TELLS and line:
        os.write(2, os.fsencode(_MARK + re.sub("[\r\n]", " ", line).strip() + "\n"))   # a name can hold a line end: the console finds no such line in the output, and shows this one
    return line


def take(stderr):
    """What a check wrote to standard error without the lines that it marked, and those."""
    lines = stderr.split("\n")
    return "\n".join(line for line in lines if not line.startswith(_MARK)), sorted({line[len(_MARK):].strip() for line in lines if line.startswith(_MARK)})
