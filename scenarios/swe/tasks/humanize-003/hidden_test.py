from humanize import ordinal


def test_teen_thirteen():
    assert ordinal(13) == "13th"
    assert ordinal(113) == "113th"
    assert ordinal(213) == "213th"


def test_other_suffixes_unchanged():
    assert [ordinal(n) for n in (1, 2, 3, 11, 12, 21, 22, 23, 111)] == [
        "1st",
        "2nd",
        "3rd",
        "11th",
        "12th",
        "21st",
        "22nd",
        "23rd",
        "111th",
    ]
