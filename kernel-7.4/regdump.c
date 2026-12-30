#include <stdio.h>
#include <stdint.h>
#include <stdlib.h>
#include <fcntl.h>
#include <unistd.h>
#include <sys/mman.h>
#include <sys/ioctl.h>
#include <linux/i2c-dev.h>

static uint32_t rd32(int memfd, uint32_t addr) {
    uint32_t page = addr & ~0xfffu;
    uint32_t off = addr & 0xfffu;
    void *m = mmap(NULL, 4096, PROT_READ, MAP_SHARED, memfd, page);
    if (m == MAP_FAILED) return 0xdeadbeef;
    uint32_t v = *(volatile uint32_t *)((char *)m + off);
    munmap(m, 4096);
    return v;
}

static void i2c_dump(int fd, uint8_t reg, int len) {
    if (write(fd, &reg, 1) != 1) { printf("0x%02x: werr\n", reg); return; }
    uint8_t buf[16] = {0};
    if (read(fd, buf, len) != len) { printf("0x%02x: rerr\n", reg); return; }
    printf("0x%02x:", reg);
    for (int i = 0; i < len; i++) printf(" %02x", buf[i]);
    printf("\n");
}

int main(void) {
    int mem = open("/dev/mem", O_RDONLY | O_SYNC);
    if (mem < 0) { perror("open /dev/mem"); return 1; }

    printf("=== GPIO1-4 DR/GDIR ===\n");
    uint32_t gb[] = {0x0209c000, 0x020a0000, 0x020a4000, 0x020a8000};
    for (int i = 0; i < 4; i++)
        printf("  GPIO%d: DR=0x%08x GDIR=0x%08x PSR=0x%08x\n", i+1, rd32(mem, gb[i]), rd32(mem, gb[i]+4), rd32(mem, gb[i]+8));

    printf("=== AUD6+MCLK+AMP IOMUXC ===\n");
    uint32_t imx[] = {0x020e004c, 0x020e0080, 0x020e0128, 0x020e0130, 0x020e0138, 0x020e0140, 0x020e0144, 0x020e014c,
                      0x020e01a4, 0x020e0224, 0x020e0614, 0x020e0618, 0x020e061c, 0x020e0620, 0x020e0624, 0x020e0628};
    for (unsigned i = 0; i < sizeof(imx)/sizeof(imx[0]); i++)
        printf("  0x%08x = 0x%08x\n", imx[i], rd32(mem, imx[i]));

    printf("=== AUDMUX 0..6 ===\n");
    for (int p = 0; p <= 6; p++)
        printf("  port %d: PTCR=0x%08x PDCR=0x%08x\n", p, rd32(mem, 0x021d8000 + p*8), rd32(mem, 0x021d8004 + p*8));

    printf("=== SSI1 ===\n");
    uint32_t ssi[] = {0x02028010, 0x02028014, 0x02028018, 0x0202801c, 0x02028020, 0x02028024, 0x02028028, 0x0202802c, 0x02028034};
    for (unsigned i = 0; i < sizeof(ssi)/sizeof(ssi[0]); i++)
        printf("  0x%08x = 0x%08x\n", ssi[i], rd32(mem, ssi[i]));

    printf("=== CCM ===\n");
    uint32_t ccm[] = {0x020c401c, 0x020c4020, 0x020c4028, 0x020c402c, 0x020c406c, 0x020c407c, 0x020c8070, 0x020c8080, 0x020c8090, 0x020c8170};
    for (unsigned i = 0; i < sizeof(ccm)/sizeof(ccm[0]); i++)
        printf("  0x%08x = 0x%08x\n", ccm[i], rd32(mem, ccm[i]));
    close(mem);

    printf("=== TAS5731 (i2c-2 @ 0x1b) ===\n");
    int i2c = open("/dev/i2c-2", O_RDWR);
    if (i2c < 0) { perror("open /dev/i2c-2"); return 1; }
    if (ioctl(i2c, I2C_SLAVE_FORCE, 0x1b) < 0) { perror("I2C_SLAVE_FORCE"); return 1; }
    uint8_t r1[] = {0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0e, 0x10, 0x11, 0x12, 0x13, 0x14, 0x19, 0x1a, 0x1b, 0x1c};
    for (unsigned i = 0; i < sizeof(r1); i++) i2c_dump(i2c, r1[i], 1);
    uint8_t r4[] = {0x20, 0x21, 0x25, 0x46, 0x50};
    for (unsigned i = 0; i < sizeof(r4); i++) i2c_dump(i2c, r4[i], 4);
    uint8_t r8[] = {0x51, 0x52, 0x53, 0x54, 0x55};
    for (unsigned i = 0; i < sizeof(r8); i++) i2c_dump(i2c, r8[i], 8);
    close(i2c);
    return 0;
}
