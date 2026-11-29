import pytest
from toolz import get_in


def test_index_out_of_range_returns_default():
    assert get_in(["rows", 5], {"rows": [1, 2]}, default=0) == 0
    assert get_in([0, 3], [[1, 2]]) is None


def test_no_default_still_raises():
    with pytest.raises(IndexError):
        get_in([0, 3], [[1, 2]], no_default=True)


def test_missing_key_returns_default():
    assert get_in(["a", "b"], {"a": {}}, default="x") == "x"
