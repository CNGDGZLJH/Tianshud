from humanize import naturalsize


def test_exact_base_decimal():
    assert naturalsize(1000) == "1.0 kB"


def test_exact_base_binary():
    assert naturalsize(1024, binary=True) == "1.0 KiB"
    assert naturalsize(1024, gnu=True) == "1.0K"


def test_neighbours_unchanged():
    assert naturalsize(999) == "999 Bytes"
    assert naturalsize(1001) == "1.0 kB"
    assert naturalsize(-1000) == "-1.0 kB"
