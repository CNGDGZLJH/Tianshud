from humanize import naturalsize


def test_float_string():
    assert naturalsize("1536.5") == "1.5 kB"


def test_scientific_string():
    assert naturalsize("2e6") == "2.0 MB"


def test_int_string_still_works():
    assert naturalsize("4096", binary=True) == "4.0 KiB"
