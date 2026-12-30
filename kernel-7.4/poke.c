#include <stdio.h>
#include <stdint.h>
#include <stdlib.h>
#include <fcntl.h>
#include <unistd.h>
#include <sys/mman.h>

static void wr32(int memfd, uint32_t addr, uint32_t val) {
    uint32_t page = addr & ~0xfffu;
    uint32_t off = addr & 0xfffu;
    void *m = mmap(NULL, 4096, PROT_READ | PROT_WRITE, MAP_SHARED, memfd, page);
    if (m == MAP_FAILED) { perror("mmap"); return; }
    volatile uint32_t *p = (volatile uint32_t *)((char *)m + off);
    printf("0x%08x: 0x%08x -> 0x%08x\n", addr, *p, val);
    *p = val;
    munmap(m, 4096);
}
static uint32_t rd32(int memfd, uint32_t addr) {
    uint32_t page = addr & ~0xfffu;
    uint32_t off = addr & 0xfffu;
    void *m = mmap(NULL, 4096, PROT_READ, MAP_SHARED, memfd, page);
    if (m == MAP_FAILED) return 0xdeadbeef;
    uint32_t v = *(volatile uint32_t *)((char *)m + off);
    munmap(m, 4096);
    return v;
}
int main(int argc, char **argv) {
    int mem = open("/dev/mem", O_RDWR | O_SYNC);
    if (mem < 0) { perror("open /dev/mem"); return 1; }
    if (argc == 2 && argv[1][0] == 'r') {
        printf("PLL_AUDIO=0x%08x\n", rd32(mem, 0x020c8070));
        printf("CCGR1=0x%08x CCGR5=0x%08x\n", rd32(mem, 0x020c406c), rd32(mem, 0x020c407c));
        return 0;
    }
    /* Match golden 3.13.0 CCM + PLL_AUDIO + CCGR1 + CCGR5 */
    wr32(mem, 0x020c406c, 0xf3ff0f00); /* CCGR1 */
    wr32(mem, 0x020c407c, 0xffff3fff); /* CCGR5 */
    wr32(mem, 0x020c8080, 0x000a7300); /* PLL_AUDIO_NUM */
    wr32(mem, 0x020c8090, 0x000f4240); /* PLL_AUDIO_DENOM */
    wr32(mem, 0x020c8070, 0x80002034); /* PLL_AUDIO div_sel=52 (1.248 GHz) */
    wr32(mem, 0x020c8170, 0x00676767); /* MISC2 */
    wr32(mem, 0x020c4028, 0x06c10cc6); /* CS1CDR */
    wr32(mem, 0x020c401c, 0x0090a800); /* CSCMR1 */
    usleep(50000);
    printf("After lock: PLL_AUDIO=0x%08x\n", rd32(mem, 0x020c8070));
    close(mem);
    return 0;
}
