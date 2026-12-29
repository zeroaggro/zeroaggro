/* Locale-independent number formatting for the canonical encoding. */
#ifndef ZA_NUMBER_H
#define ZA_NUMBER_H

#include <stdbool.h>
#include <stddef.h>

/* Longest output: "-0.00000" + 17 digits, "-d.<16 digits>e-308" or a sign and
 * 21 digits. */
#define ZA_NUMBER_BUF 32

bool za_is_finite(double value);

/* Writes a finite value in the ECMAScript Number::toString form (the shortest
 * decimal that round-trips; "0" for -0) without a NUL and returns its length. */
size_t za_format_number(double value, char out[ZA_NUMBER_BUF]);

#endif
