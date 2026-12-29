/* The built-in HTTP transport: WinHTTP on Windows, libcurl elsewhere when built
 * with ZA_HAS_CURL. */
#ifndef ZA_TRANSPORT_H
#define ZA_TRANSPORT_H

#include "zeroaggro_analytics.h"

/* Returns the built-in transport, or NULL if this build has none. */
za_http_post_fn za_builtin_transport(void);

#endif
