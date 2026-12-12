/* A freestanding object needs neither a cross-platform libc nor a linker. */
unsigned checksum(const unsigned char *data, unsigned length) {
    unsigned sum = 0;
    for (unsigned i = 0; i < length; ++i)
        sum += data[i];
    return sum;
}
