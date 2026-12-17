cmake_minimum_required(VERSION 3.22.1)
project(lanmatepty CXX)

# forkpty 所在的库：Android 上在 bionic 的 libc 里，桌面 glibc 上在 libutil 里。
add_library(lanmatepty SHARED lanmate_pty.cpp)
if(NOT ANDROID)
    find_library(UTIL_LIB util)
    if(UTIL_LIB)
        target_link_libraries(lanmatepty ${UTIL_LIB})
    endif()
endif()
