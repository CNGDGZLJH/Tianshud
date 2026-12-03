from toolz import partition_all


def test_list_last_chunk():
    assert list(partition_all(2, [1, 2, 3, 4, 5])) == [(1, 2), (3, 4), (5,)]
    assert list(partition_all(3, list(range(8))))[-1] == (6, 7)


def test_iterator_and_even_split():
    assert list(partition_all(2, iter([1, 2, 3]))) == [(1, 2), (3,)]
    assert list(partition_all(2, [1, 2, 3, 4])) == [(1, 2), (3, 4)]
