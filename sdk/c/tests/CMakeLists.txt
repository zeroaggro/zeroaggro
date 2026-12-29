add_executable(zeroaggro_analytics_tests
  json.c
  json.h
  test.h
  test_client.c
  test_main.c
  test_transport.c
  test_wire.c)
# The tests borrow the library's portable threads and clock (za_platform.h).
target_include_directories(zeroaggro_analytics_tests PRIVATE ../src)
target_compile_options(zeroaggro_analytics_tests PRIVATE ${ZA_COMPILE_OPTIONS})
target_link_libraries(zeroaggro_analytics_tests PRIVATE zeroaggro_analytics_static Threads::Threads)
target_compile_definitions(zeroaggro_analytics_tests PRIVATE
  ZA_TESTDATA_DIR="${CMAKE_CURRENT_SOURCE_DIR}/../../../pkg/analytics/testdata")
if(WIN32)
  target_compile_definitions(zeroaggro_analytics_tests PRIVATE _WIN32_WINNT=0x0601)
  target_link_libraries(zeroaggro_analytics_tests PRIVATE ws2_32)
elseif(ZA_ENABLE_CURL)
  target_compile_definitions(zeroaggro_analytics_tests PRIVATE ZA_HAS_CURL)
endif()

foreach(suite wire client transport)
  add_test(NAME ${suite} COMMAND zeroaggro_analytics_tests ${suite})
  set_tests_properties(${suite} PROPERTIES TIMEOUT 60)
endforeach()

# A consumer of the shared library, as C and (if there is a compiler) as C++.
# It proves that the header works in both and that every function is exported.
add_executable(zeroaggro_analytics_consumer_c consumer.c)
set(ZA_CONSUMERS zeroaggro_analytics_consumer_c)
include(CheckLanguage)
check_language(CXX)
if(CMAKE_CXX_COMPILER)
  enable_language(CXX)
  add_executable(zeroaggro_analytics_consumer_cpp consumer.cpp)
  target_compile_features(zeroaggro_analytics_consumer_cpp PRIVATE cxx_std_11)
  list(APPEND ZA_CONSUMERS zeroaggro_analytics_consumer_cpp)
endif()
foreach(target ${ZA_CONSUMERS})
  target_compile_options(${target} PRIVATE ${ZA_COMPILE_OPTIONS})
  target_link_libraries(${target} PRIVATE zeroaggro_analytics)
  add_test(NAME ${target} COMMAND ${target})
endforeach()
if(WIN32) # Windows finds the DLL next to the program
  set_target_properties(zeroaggro_analytics zeroaggro_analytics_tests ${ZA_CONSUMERS} PROPERTIES
    RUNTIME_OUTPUT_DIRECTORY ${PROJECT_BINARY_DIR}/$<0:>)
endif()
