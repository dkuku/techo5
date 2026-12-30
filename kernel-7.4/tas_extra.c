#include <stdio.h>
#include <stdint.h>
#include <fcntl.h>
#include <unistd.h>
#include <sys/ioctl.h>
#include <linux/i2c-dev.h>
static void dump(int fd, uint8_t reg, int len) {
    if (write(fd, &reg, 1) != 1) { printf("0x%02x: werr\n", reg); return; }
    uint8_t b[16]={0};
    if (read(fd, b, len) != len) { printf("0x%02x: rerr\n", reg); return; }
    printf("0x%02x:", reg); for (int i=0;i<len;i++) printf(" %02x", b[i]); printf("\n");
}
int main(void) {
    int fd = open("/dev/i2c-2", O_RDWR);
    ioctl(fd, I2C_SLAVE_FORCE, 0x1b);
    uint8_t regs[] = {0x02, 0x05, 0x06, 0x07, 0x19, 0x1b, 0x1c, 0x46, 0x50, 0x51, 0x52, 0x53, 0x54, 0x55, 0x60, 0x61, 0x62};
    for (unsigned i=0;i<sizeof(regs);i++) dump(fd, regs[i], regs[i]>=0x51 && regs[i]<=0x55 ? 8 : (regs[i]>=0x46 ? 4 : 1));
    return 0;
}
