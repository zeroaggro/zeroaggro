# ZeroAggro Analytics SDK for C11. See README.md.
#
#   cmake -S . -B build && cmake --build build && ctest --test-dir build
cmake_minimum_required(VERSION 3.16)
project(zeroaggro_analytics VERSION 0.1.0 LANGUAGES C)

if(NOT CMAKE_BUILD_TYPE AND NOT CMAKE_CONFIGURATION_TYPES)
  set(CMAKE_BUILD_TYPE Release CACHE STRING "Build type" FORCE)
endif()

option(ZA_BUILD_TESTS "Build the test suite" ON)
option(ZA_WARNINGS_AS_ERRORS "Treat compiler warnings as errors" OFF)

# The built-in transport is WinHTTP on Windows. Elsewhere it is libcurl, used
# if it is found; without it every client needs za_options::http_post.
if(NOT WIN32)
  find_package(CURL QUIET)
  option(ZA_ENABLE_CURL "Use libcurl as the built-in transport" ${CURL_FOUND})
  if(ZA_ENABLE_CURL AND NOT CURL_FOUND)
    message(FATAL_ERROR "ZA_ENABLE_CURL is ON, but libcurl was not found")
  endif()
endif()

set(THREADS_PREFER_PTHREAD_FLAG ON)
find_package(Threads REQUIRED)

if(MSVC)
  set(ZA_COMPILE_OPTIONS /W4 /utf-8 $<$<BOOL:${ZA_WARNINGS_AS_ERRORS}>:/WX>)
else()
  set(ZA_COMPILE_OPTIONS -Wall -Wextra $<$<BOOL:${ZA_WARNINGS_AS_ERRORS}>:-Werror>)
endif()

set(ZA_SOURCES
  include/zeroaggro_analytics.h
  src/za_number.c
  src/za_number.h
  src/za_platform.c
  src/za_platform.h
  src/za_transport.h
  src/za_transport_curl.c
  src/za_transport_winhttp.c
  src/za_wire.c
  src/za_wire.h
  src/zeroaggro_analytics.c)

add_library(zeroaggro_analytics SHARED ${ZA_SOURCES})
add_library(zeroaggro_analytics_static STATIC ${ZA_SOURCES})

foreach(target zeroaggro_analytics zeroaggro_analytics_static)
  target_include_directories(${target} PUBLIC
    $<BUILD_INTERFACE:${CMAKE_CURRENT_SOURCE_DIR}/include>
    $<INSTALL_INTERFACE:include>)
  target_compile_features(${target} PUBLIC c_std_11)
  target_compile_options(${target} PRIVATE ${ZA_COMPILE_OPTIONS})
  set_target_properties(${target} PROPERTIES
    C_EXTENSIONS OFF
    C_VISIBILITY_PRESET hidden
    POSITION_INDEPENDENT_CODE ON)
  target_link_libraries(${target} PRIVATE Threads::Threads)
  if(WIN32)
    target_compile_definitions(${target} PRIVATE _WIN32_WINNT=0x0601)
    target_link_libraries(${target} PRIVATE winhttp bcrypt)
  elseif(ZA_ENABLE_CURL)
    target_compile_definitions(${target} PRIVATE ZA_HAS_CURL)
    target_link_libraries(${target} PRIVATE CURL::libcurl)
  endif()
endforeach()

target_compile_definitions(zeroaggro_analytics PRIVATE ZA_BUILDING_DLL)
target_compile_definitions(zeroaggro_analytics_static PUBLIC ZA_STATIC)
if(WIN32)
  # zeroaggro_analytics.dll with every compiler. The static library keeps its
  # own name, because the DLL's import library is zeroaggro_analytics.lib.
  set_target_properties(zeroaggro_analytics PROPERTIES PREFIX "")
else()
  set_target_properties(zeroaggro_analytics PROPERTIES
    VERSION ${PROJECT_VERSION} SOVERSION ${PROJECT_VERSION_MAJOR})
  set_target_properties(zeroaggro_analytics_static PROPERTIES OUTPUT_NAME zeroaggro_analytics)
endif()

include(GNUInstallDirs)
install(TARGETS zeroaggro_analytics zeroaggro_analytics_static
  RUNTIME DESTINATION ${CMAKE_INSTALL_BINDIR}
  LIBRARY DESTINATION ${CMAKE_INSTALL_LIBDIR}
  ARCHIVE DESTINATION ${CMAKE_INSTALL_LIBDIR})
install(FILES include/zeroaggro_analytics.h DESTINATION ${CMAKE_INSTALL_INCLUDEDIR})

if(ZA_BUILD_TESTS)
  enable_testing()
  add_subdirectory(tests)
endif()
