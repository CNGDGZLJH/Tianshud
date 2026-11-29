"""minicalc：只用来演示和测试任务格式的小库，不是正式任务集的一部分。"""


def clamp(x, lo, hi):
    """把 x 限制在 [lo, hi] 区间内。"""
    if lo > hi:
        raise ValueError("lo 不能大于 hi")
    if x < lo:
        return lo
    if x > hi:
        return hi
    return x


def mean(xs):
    """算术平均；空序列返回 0.0。"""
    if not xs:
        return 0.0
    return sum(xs) / len(xs)
