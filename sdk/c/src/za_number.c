/* Shortest round-trip formatting of doubles (Steele & White / Dragon4 with
 * exact integer arithmetic).
 *
 * printf and strtod are not used on purpose: they follow the process locale
 * and the floating-point rounding mode, both of which a game may change, and
 * older C runtimes do not round correctly. */
#include "za_number.h"

#include <stdbool.h>
#include <stdint.h>
#include <string.h>

/* The largest value is about 10^324 * 2^54 < 2^1152. */
#define BIG_LIMBS 40

typedef struct big {
    uint32_t limb[BIG_LIMBS]; /* little endian */
    int count;                /* limbs in use; the top one is not 0 */
} big;

static void big_set(big *a, uint64_t v)
{
    memset(a, 0, sizeof *a);
    a->limb[0] = (uint32_t)v;
    a->limb[1] = (uint32_t)(v >> 32);
    a->count = a->limb[1] != 0 ? 2 : (a->limb[0] != 0 ? 1 : 0);
}

static void big_mul(big *a, uint32_t m)
{
    uint64_t carry = 0;
    for (int i = 0; i < a->count; i++) {
        carry += (uint64_t)a->limb[i] * m;
        a->limb[i] = (uint32_t)carry;
        carry >>= 32;
    }
    if (carry != 0) {
        a->limb[a->count++] = (uint32_t)carry;
    }
}

static void big_mul_pow10(big *a, int n)
{
    for (; n >= 9; n -= 9) {
        big_mul(a, 1000000000u);
    }
    for (; n > 0; n--) {
        big_mul(a, 10u);
    }
}

static void big_shl(big *a, int bits)
{
    for (; bits >= 31; bits -= 31) {
        big_mul(a, 1u << 31);
    }
    big_mul(a, 1u << bits);
}

static int big_cmp(const big *a, const big *b)
{
    if (a->count != b->count) {
        return a->count < b->count ? -1 : 1;
    }
    for (int i = a->count - 1; i >= 0; i--) {
        if (a->limb[i] != b->limb[i]) {
            return a->limb[i] < b->limb[i] ? -1 : 1;
        }
    }
    return 0;
}

/* a += b */
static void big_add(big *a, const big *b)
{
    uint64_t carry = 0;
    int n = a->count > b->count ? a->count : b->count;
    for (int i = 0; i < n; i++) {
        carry += (uint64_t)a->limb[i] + b->limb[i];
        a->limb[i] = (uint32_t)carry;
        carry >>= 32;
    }
    if (carry != 0) {
        a->limb[n++] = (uint32_t)carry;
    }
    a->count = n;
}

/* a -= b, for a >= b */
static void big_sub(big *a, const big *b)
{
    uint64_t borrow = 0;
    for (int i = 0; i < a->count; i++) {
        uint64_t d = (uint64_t)a->limb[i] - b->limb[i] - borrow;
        a->limb[i] = (uint32_t)d;
        borrow = (d >> 32) & 1u;
    }
    while (a->count > 0 && a->limb[a->count - 1] == 0) {
        a->count--;
    }
}

/* Compares a + b with c. */
static int big_cmp_sum(const big *a, const big *b, const big *c)
{
    big sum = *a;
    big_add(&sum, b);
    return big_cmp(&sum, c);
}

/* Writes the shortest digits that round-trip the positive value
 * mantissa * 2^exponent (of several, the closest) and returns their number.
 * The value is 0.d1d2d3... * 10^point. */
static int shortest_digits(uint64_t mantissa, int exponent, bool lower_is_closer,
                           char digits[17], int *point)
{
    /* value = r / s; the neighbours' midpoints are at distance m_minus / s and
     * m_plus / s. Everything is scaled by 2 (4 when the gap below is half the
     * gap above) to stay in integers. */
    big r, s, m_minus, m_plus;
    int extra = lower_is_closer ? 2 : 1;
    big_set(&r, mantissa);
    big_set(&s, 1);
    big_set(&m_minus, 1);
    big_set(&m_plus, lower_is_closer ? 2 : 1);
    big_shl(&r, extra);
    big_shl(&s, extra);
    if (exponent >= 0) {
        big_shl(&r, exponent);
        big_shl(&m_minus, exponent);
        big_shl(&m_plus, exponent);
    } else {
        big_shl(&s, -exponent);
    }

    /* A decimal exactly on a midpoint reads back as the even mantissa. */
    bool inclusive = (mantissa & 1u) == 0;

    /* k = floor(log10(2^floor(log2(value)))) + 1 is right or one too small. */
    int log2_floor = exponent - 1;
    for (uint64_t m = mantissa; m != 0; m >>= 1) {
        log2_floor++;
    }
    int64_t scaled = (int64_t)log2_floor * 315653; /* log10(2) * 2^20 */
    int k = (int)(scaled >= 0 ? scaled / 1048576 : -((-scaled + 1048575) / 1048576)) + 1;
    if (k >= 0) {
        big_mul_pow10(&s, k);
    } else {
        big_mul_pow10(&r, -k);
        big_mul_pow10(&m_minus, -k);
        big_mul_pow10(&m_plus, -k);
    }
    int high = big_cmp_sum(&r, &m_plus, &s);
    if (inclusive ? high >= 0 : high > 0) {
        k++;
    } else {
        big_mul(&r, 10);
        big_mul(&m_minus, 10);
        big_mul(&m_plus, 10);
    }
    *point = k;

    int n = 0;
    for (;;) {
        int digit = 0;
        while (big_cmp(&r, &s) >= 0) {
            big_sub(&r, &s);
            digit++;
        }
        int low_cmp = big_cmp(&r, &m_minus);
        int high_cmp = big_cmp_sum(&r, &m_plus, &s);
        bool low = inclusive ? low_cmp <= 0 : low_cmp < 0;
        bool up = inclusive ? high_cmp >= 0 : high_cmp > 0;
        if (low && up) {
            /* Both neighbours round-trip: take the closer, on a tie the even. */
            int half = big_cmp_sum(&r, &r, &s);
            up = half > 0 || (half == 0 && (digit & 1) != 0);
        }
        /* digit + 1 is at most 9: a carry would mean that a shorter output had
         * already round-tripped. */
        digits[n++] = (char)('0' + digit + (up ? 1 : 0));
        if (low || up) {
            return n;
        }
        big_mul(&r, 10);
        big_mul(&m_minus, 10);
        big_mul(&m_plus, 10);
    }
}

static uint64_t double_bits(double value)
{
    uint64_t bits;
    memcpy(&bits, &value, sizeof bits);
    return bits;
}

/* Tests the bits, because -ffast-math lets compilers drop isfinite(). */
bool za_is_finite(double value)
{
    return ((double_bits(value) >> 52) & 0x7ffu) != 0x7ffu;
}

size_t za_format_number(double value, char out[ZA_NUMBER_BUF])
{
    uint64_t bits = double_bits(value);
    uint64_t fraction = bits & 0xfffffffffffffu;
    int biased = (int)((bits >> 52) & 0x7ffu);
    size_t len = 0;

    if (biased == 0 && fraction == 0) {
        out[len++] = '0'; /* also for -0 */
        return len;
    }
    if ((bits >> 63) != 0) {
        out[len++] = '-';
    }

    char digits[17];
    int point;
    int n;
    if (biased == 0) {
        n = shortest_digits(fraction, -1074, false, digits, &point);
    } else {
        n = shortest_digits(fraction | (1ull << 52), biased - 1075,
                            fraction == 0 && biased > 1, digits, &point);
    }

    if (point > 0 && point <= 21) { /* 1200, 12.5 */
        for (int i = 0; i < n || i < point; i++) {
            if (i == point) {
                out[len++] = '.';
            }
            out[len++] = i < n ? digits[i] : '0';
        }
    } else if (point > -6 && point <= 0) { /* 0.00125 */
        out[len++] = '0';
        out[len++] = '.';
        for (int i = point; i < 0; i++) {
            out[len++] = '0';
        }
        memcpy(out + len, digits, (size_t)n);
        len += (size_t)n;
    } else { /* 1.25e-7, 1e+21 */
        out[len++] = digits[0];
        if (n > 1) {
            out[len++] = '.';
            memcpy(out + len, digits + 1, (size_t)(n - 1));
            len += (size_t)(n - 1);
        }
        int e = point - 1;
        out[len++] = 'e';
        out[len++] = e < 0 ? '-' : '+';
        if (e < 0) {
            e = -e;
        }
        if (e >= 100) {
            out[len++] = (char)('0' + e / 100);
        }
        if (e >= 10) {
            out[len++] = (char)('0' + e / 10 % 10);
        }
        out[len++] = (char)('0' + e % 10);
    }
    return len;
}
