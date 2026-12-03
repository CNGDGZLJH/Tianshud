from toolz import update_in


def test_missing_key_gets_none():
    assert update_in({}, ["a"], lambda x: x) == {"a": None}
    assert update_in({}, ["a", "b"], lambda x: x is None) == {"a": {"b": True}}


def test_existing_and_explicit_default():
    assert update_in({"a": 1}, ["a"], lambda x: x + 1) == {"a": 2}
    assert update_in({}, ["a"], lambda x: x + 1, default=10) == {"a": 11}
