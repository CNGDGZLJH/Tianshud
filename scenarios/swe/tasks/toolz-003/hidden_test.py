from toolz import tail


def test_generator():
    assert tail(2, (x for x in range(5))) == (3, 4)


def test_iterator():
    assert tail(2, iter([1, 2, 3])) == (2, 3)


def test_list_still_sliced():
    assert tail(2, [10, 20, 30]) == [20, 30]
