from inflection import parameterize


def test_default_separator_is_dash():
    assert parameterize("Donald E. Knuth") == "donald-e-knuth"
    assert parameterize("  Hello, World!  ") == "hello-world"


def test_explicit_separator():
    assert parameterize("Donald E. Knuth", "_") == "donald_e_knuth"
