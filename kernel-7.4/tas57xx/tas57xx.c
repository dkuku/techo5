// SPDX-License-Identifier: GPL-2.0
/*
 * TAS57XX (TAS5731) ASoC codec driver for Aether Cone
 *
 * Ported from stock kernel 3.13 driver (Morse Project) to kernel 6.x.
 * The TAS5731M is P2P compatible with TAS5727, NOT TAS5711.
 *
 * Key differences from mainline tas571x driver:
 *  - 2.1 mode support (SYS_CTRL2 bit 2)
 *  - Mute via SOFT_MUTE register, not SYS_CTRL2 shutdown
 *  - Direct GPIO management for boost power, PDN, and reset
 *  - 240ms OSC_TRIM stabilization (vs 50ms in mainline)
 *  - Proper power-up sequencing with boost charge time
 */

#include <linux/module.h>
#include <linux/slab.h>
#include <linux/delay.h>
#include <linux/gpio/consumer.h>
#include <linux/regmap.h>
#include <linux/i2c.h>
#include <linux/clk.h>
#include <sound/pcm.h>
#include <sound/pcm_params.h>
#include <sound/soc.h>
#include <sound/tlv.h>

/* Registers */
#define TAS57XX_REG_CLK_CTRL		0x00
#define TAS57XX_REG_DEV_ID		0x01
#define TAS57XX_REG_ERR_STATUS		0x02
#define TAS57XX_REG_SYS_CTRL1		0x03
#define TAS57XX_REG_SDI			0x04
#define TAS57XX_REG_SYS_CTRL2		0x05
#define TAS57XX_REG_SOFT_MUTE		0x06
#define TAS57XX_REG_MASTER_VOL		0x07
#define TAS57XX_REG_CH1_VOL		0x08
#define TAS57XX_REG_CH2_VOL		0x09
#define TAS57XX_REG_CH3_VOL		0x0a
#define TAS57XX_REG_VOL_CFG		0x0e
#define TAS57XX_REG_MOD_LIMIT		0x10
#define TAS57XX_REG_IC_DLY_CH1		0x11
#define TAS57XX_REG_IC_DLY_CH2		0x12
#define TAS57XX_REG_IC_DLY_CH3		0x13
#define TAS57XX_REG_IC_DLY_CH4		0x14
#define TAS57XX_REG_START_STOP		0x1a
#define TAS57XX_REG_OSC_TRIM		0x1b
#define TAS57XX_REG_BKND_ERR		0x1c
#define TAS57XX_REG_INPUT_MUX		0x20
#define TAS57XX_REG_CH4_SEL		0x21
#define TAS57XX_REG_PWM_MUX		0x25

/* SYS_CTRL2 bits */
#define TAS57XX_CTRL2_MIDZ		0x80
#define TAS57XX_CTRL2_SHUTDOWN		0x40
#define TAS57XX_CTRL2_MODE_21		0x04

/* Soft mute bits */
#define TAS57XX_MUTE_CH1		0x01
#define TAS57XX_MUTE_CH2		0x02
#define TAS57XX_MUTE_CH3		0x04
#define TAS57XX_MUTE_ALL		0x07

/* SDI format bits */
#define TAS57XX_SDI_FMT_MASK		0x0f

/* VOL_CFG 2.1 mode bits */
#define TAS57XX_VOL_21_BITS		0x60

#define TAS57XX_PCM_FORMATS	(SNDRV_PCM_FMTBIT_S16_LE | \
				 SNDRV_PCM_FMTBIT_S24_LE | \
				 SNDRV_PCM_FMTBIT_S32_LE)

#define TAS57XX_PCM_RATES	(SNDRV_PCM_RATE_8000_48000)

struct tas57xx_private {
	struct regmap *regmap;
	struct i2c_client *i2c;
	struct clk *mclk;
	struct snd_soc_component *component;
	unsigned int format;
	struct gpio_desc *boost_pwr;
	struct gpio_desc *nreset;
	struct gpio_desc *npdn;
	int mode;		/* SYS_CTRL2 mode bits */
	u32 input_mux;
	u32 output_mux;
	u32 ch4_select;
	u8 init_master_vol;
	u8 init_ch1_vol;
	u8 init_ch2_vol;
	u8 init_ch3_vol;
	u8 sdi_fmt;
	bool started;
};

/* regmap config — only 1-byte registers 0x00–0x1f via regmap */
static const struct reg_default tas57xx_reg_defaults[] = {
	{ TAS57XX_REG_CLK_CTRL,    0x6c },
	{ TAS57XX_REG_DEV_ID,      0x00 },
	{ TAS57XX_REG_ERR_STATUS,  0x00 },
	{ TAS57XX_REG_SYS_CTRL1,  0xa0 },
	{ TAS57XX_REG_SDI,         0x05 },
	{ TAS57XX_REG_SYS_CTRL2,  0x40 },
	{ TAS57XX_REG_SOFT_MUTE,  0x00 },
	{ TAS57XX_REG_MASTER_VOL, 0xff },
	{ TAS57XX_REG_CH1_VOL,    0x30 },
	{ TAS57XX_REG_CH2_VOL,    0x30 },
	{ TAS57XX_REG_CH3_VOL,    0x30 },
	{ TAS57XX_REG_VOL_CFG,    0x91 },
	{ TAS57XX_REG_MOD_LIMIT,  0x02 },
	{ TAS57XX_REG_IC_DLY_CH1, 0xac },
	{ TAS57XX_REG_IC_DLY_CH2, 0x54 },
	{ TAS57XX_REG_IC_DLY_CH3, 0xac },
	{ TAS57XX_REG_IC_DLY_CH4, 0x54 },
	{ TAS57XX_REG_START_STOP, 0x0f },
	{ TAS57XX_REG_OSC_TRIM,   0x82 },
	{ TAS57XX_REG_BKND_ERR,   0x02 },
};

static bool tas57xx_volatile_reg(struct device *dev, unsigned int reg)
{
	switch (reg) {
	case TAS57XX_REG_CLK_CTRL:
	case TAS57XX_REG_DEV_ID:
	case TAS57XX_REG_ERR_STATUS:
	case TAS57XX_REG_OSC_TRIM:
		return true;
	}
	return false;
}

static bool tas57xx_accessible_reg(struct device *dev, unsigned int reg)
{
	if (reg > 0x1f)
		return false;
	switch (reg) {
	case 0x0b: case 0x0c: case 0x0d: case 0x0f:
	case 0x15: case 0x16: case 0x17: case 0x18:
	case 0x1d: case 0x1e: case 0x1f:
		return false;
	}
	return true;
}

static const struct regmap_config tas57xx_regmap = {
	.reg_bits		= 8,
	.val_bits		= 8,
	.max_register		= 0x1f,
	.reg_defaults		= tas57xx_reg_defaults,
	.num_reg_defaults	= ARRAY_SIZE(tas57xx_reg_defaults),
	.cache_type		= REGCACHE_RBTREE,
	.volatile_reg		= tas57xx_volatile_reg,
	.readable_reg		= tas57xx_accessible_reg,
	.writeable_reg		= tas57xx_accessible_reg,
};

/* Write multi-byte register (4 bytes) via raw I2C */
static int tas57xx_write_reg32(struct i2c_client *i2c, u8 reg, u32 val)
{
	u8 buf[5];

	buf[0] = reg;
	buf[1] = (val >> 24) & 0xff;
	buf[2] = (val >> 16) & 0xff;
	buf[3] = (val >> 8) & 0xff;
	buf[4] = val & 0xff;

	return i2c_master_send(i2c, buf, 5) == 5 ? 0 : -EIO;
}

static int tas57xx_write_block(struct i2c_client *i2c, u8 reg, const u8 *data, size_t len)
{
	u8 buf[21];

	if (len > 20)
		return -EINVAL;
	buf[0] = reg;
	memcpy(&buf[1], data, len);
	return i2c_master_send(i2c, buf, len + 1) == (int)(len + 1) ? 0 : -EIO;
}

/* Factory Aether Cone DRC1/DRC2 limiter coefficients (from stock 3.13.0 tas57xx_setup). */
static void tas57xx_load_factory_drc(struct i2c_client *i2c)
{
	static const struct {
		u8 reg;
		u8 len;
		u8 data[8];
	} drc[] = {
		{ 0x3a, 8, { 0x00, 0x00, 0x01, 0x5d, 0x00, 0x7f, 0xfe, 0xa1 } },
		{ 0x3b, 8, { 0x00, 0x00, 0x06, 0xd3, 0x00, 0x7f, 0xf9, 0x2b } },
		{ 0x3c, 8, { 0x00, 0x00, 0x00, 0xad, 0x00, 0x7f, 0xff, 0x51 } },
		{ 0x3d, 8, { 0x00, 0x00, 0x01, 0x5d, 0x00, 0x7f, 0xfe, 0xa1 } },
		{ 0x3e, 8, { 0x00, 0x00, 0x03, 0x66, 0x00, 0x7f, 0xfc, 0x96 } },
		{ 0x3f, 8, { 0x00, 0x00, 0x00, 0xad, 0x00, 0x7f, 0xff, 0x51 } },
		{ 0x40, 4, { 0xfd, 0x6c, 0xed, 0xf2 } },
		{ 0x41, 4, { 0x03, 0x81, 0x47, 0xaf } },
		{ 0x42, 4, { 0x00, 0x08, 0x42, 0x10 } },
		{ 0x43, 4, { 0xfd, 0x57, 0xab, 0x4c } },
		{ 0x44, 4, { 0x03, 0x84, 0x21, 0x09 } },
		{ 0x45, 4, { 0x00, 0x08, 0x42, 0x10 } },
		{ 0x46, 4, { 0x00, 0x00, 0x00, 0x03 } },
	};
	unsigned int i;

	for (i = 0; i < ARRAY_SIZE(drc); i++)
		tas57xx_write_block(i2c, drc[i].reg, drc[i].data, drc[i].len);
}

/* Hardware start — power up, init, exit shutdown */
static int tas57xx_start(struct snd_soc_component *component)
{
	struct tas57xx_private *priv = snd_soc_component_get_drvdata(component);
	int ret, err;

	if (priv->started)
		return 0;

	/* Power-up sequence: PDN deasserted (phys HIGH) → boost on → wait → reset pulse → wait */
	if (priv->npdn)
		gpiod_set_value_cansleep(priv->npdn, 0);

	if (priv->boost_pwr) {
		gpiod_set_value_cansleep(priv->boost_pwr, 1);
		msleep(100); /* boost capacitor charge time */
	}

	if (priv->nreset) {
		gpiod_set_value_cansleep(priv->nreset, 1);
		usleep_range(100, 200);
		gpiod_set_value_cansleep(priv->nreset, 0);
		msleep(15);
	}

	/* Hardware was just reset; invalidate regcache so sync writes everything back. */
	regcache_mark_dirty(priv->regmap);

	/* Trigger oscillator trim and wait */
	ret = regmap_write(priv->regmap, TAS57XX_REG_OSC_TRIM, 0x00);
	if (ret < 0)
		return ret;
	msleep(240);

	/* Clear sticky error bits */
	regmap_write(priv->regmap, TAS57XX_REG_ERR_STATUS, 0x00);

	/* Match stock 3.13.0 golden tas57xx_setup values */
	regmap_write(priv->regmap, TAS57XX_REG_CLK_CTRL, 0x6c);
	regmap_write(priv->regmap, TAS57XX_REG_SYS_CTRL1, 0xa0);
	regmap_write(priv->regmap, TAS57XX_REG_SDI, priv->sdi_fmt ? priv->sdi_fmt : 0x03);
	regmap_write(priv->regmap, TAS57XX_REG_MOD_LIMIT, 0x02);
	regmap_write(priv->regmap, TAS57XX_REG_IC_DLY_CH1, 0xac);
	regmap_write(priv->regmap, TAS57XX_REG_IC_DLY_CH2, 0x54);
	regmap_write(priv->regmap, TAS57XX_REG_IC_DLY_CH3, 0xac);
	regmap_write(priv->regmap, TAS57XX_REG_IC_DLY_CH4, 0x30);

	/* Start/stop period with timer enabled */
	regmap_write(priv->regmap, TAS57XX_REG_START_STOP, 0x8f);

	/* Mute all channels during init */
	regmap_write(priv->regmap, TAS57XX_REG_SOFT_MUTE, TAS57XX_MUTE_ALL);

	/* Set 2.1 volume mode */
	regmap_update_bits(priv->regmap, TAS57XX_REG_VOL_CFG,
			   TAS57XX_VOL_21_BITS, TAS57XX_VOL_21_BITS);

	/* Write multi-byte routing registers */
	tas57xx_write_reg32(priv->i2c, TAS57XX_REG_INPUT_MUX, priv->input_mux);
	tas57xx_write_reg32(priv->i2c, TAS57XX_REG_CH4_SEL, priv->ch4_select);
	tas57xx_write_reg32(priv->i2c, TAS57XX_REG_PWM_MUX, priv->output_mux);

	/* Load factory DRC1/DRC2 limiter coefficients to prevent distortion at high volume */
	tas57xx_load_factory_drc(priv->i2c);

	/* Sync cached ALSA volumes & controls after reset */
	regcache_sync(priv->regmap);

	/* Re-assert SDI and SYS_CTRL2 (mode bits + shutdown) before exiting shutdown */
	regmap_write(priv->regmap, TAS57XX_REG_SDI, priv->sdi_fmt ? priv->sdi_fmt : 0x03);
	regmap_write(priv->regmap, TAS57XX_REG_SYS_CTRL2,
		     priv->mode | TAS57XX_CTRL2_SHUTDOWN);
	msleep(50);

	/* Exit shutdown (keep mode bits!) */
	regmap_write(priv->regmap, TAS57XX_REG_SYS_CTRL2, priv->mode);

	/* Unmute */
	regmap_write(priv->regmap, TAS57XX_REG_SOFT_MUTE, 0x00);

	/* Clear any boot-time sticky error and check */
	regmap_write(priv->regmap, TAS57XX_REG_ERR_STATUS, 0x00);
	regmap_read(priv->regmap, TAS57XX_REG_ERR_STATUS, &err);
	if (err != 0)
		dev_warn(component->dev,
			 "TAS57XX error after start: 0x%02x\n", err);

	priv->started = true;
	return 0;
}

/* Hardware stop — mute, shutdown, power down */
static int tas57xx_stop(struct snd_soc_component *component)
{
	struct tas57xx_private *priv = snd_soc_component_get_drvdata(component);

	if (!priv->started)
		return 0;

	regmap_write(priv->regmap, TAS57XX_REG_SOFT_MUTE, TAS57XX_MUTE_ALL);
	regmap_write(priv->regmap, TAS57XX_REG_SYS_CTRL2,
		     TAS57XX_CTRL2_SHUTDOWN);
	usleep_range(1000, 2000);

	priv->started = false;
	return 0;
}

/* DAI ops */
static int tas57xx_set_dai_fmt(struct snd_soc_dai *dai, unsigned int format)
{
	struct snd_soc_component *component = dai->component;
	struct tas57xx_private *priv = snd_soc_component_get_drvdata(component);

	if ((format & SND_SOC_DAIFMT_CLOCK_PROVIDER_MASK) != SND_SOC_DAIFMT_CBC_CFC) {
		dev_err(component->dev, "TAS57XX can only be clock slave\n");
		return -EINVAL;
	}

	priv->format = format;
	return 0;
}

static int tas57xx_hw_params(struct snd_pcm_substream *substream,
			     struct snd_pcm_hw_params *params,
			     struct snd_soc_dai *dai)
{
	struct snd_soc_component *component = dai->component;
	struct tas57xx_private *priv = snd_soc_component_get_drvdata(component);
	u8 val;

	switch (priv->format & SND_SOC_DAIFMT_FORMAT_MASK) {
	case SND_SOC_DAIFMT_RIGHT_J:
		val = 0x00;
		break;
	case SND_SOC_DAIFMT_I2S:
		val = 0x03;
		break;
	case SND_SOC_DAIFMT_LEFT_J:
		val = 0x06;
		break;
	default:
		return -EINVAL;
	}

	if (params_width(params) >= 24)
		val += 2;
	else if (params_width(params) >= 20)
		val += 1;

	priv->sdi_fmt = val;
	return regmap_update_bits(priv->regmap, TAS57XX_REG_SDI,
				  TAS57XX_SDI_FMT_MASK, val);
}

static int tas57xx_mute_stream(struct snd_soc_dai *dai, int mute, int direction)
{
	struct snd_soc_component *component = dai->component;
	struct tas57xx_private *priv = snd_soc_component_get_drvdata(component);

	/* Use soft mute, NOT SYS_CTRL2 shutdown — preserves 2.1 mode bits */
	return regmap_write(priv->regmap, TAS57XX_REG_SOFT_MUTE,
			    mute ? TAS57XX_MUTE_ALL : 0);
}

static const struct snd_soc_dai_ops tas57xx_dai_ops = {
	.set_fmt	= tas57xx_set_dai_fmt,
	.hw_params	= tas57xx_hw_params,
	.mute_stream	= tas57xx_mute_stream,
	.no_capture_mute = 1,
};

/* ALSA controls */
static const DECLARE_TLV_DB_SCALE(tas57xx_vol_tlv, -10350, 50, 1);

static const struct snd_kcontrol_new tas57xx_controls[] = {
	SOC_SINGLE_TLV("Master Volume", TAS57XX_REG_MASTER_VOL,
		       0, 0xff, 1, tas57xx_vol_tlv),
	SOC_DOUBLE_R_TLV("Speaker Volume",
			 TAS57XX_REG_CH1_VOL, TAS57XX_REG_CH2_VOL,
			 0, 0xff, 1, tas57xx_vol_tlv),
	SOC_DOUBLE("Speaker Switch", TAS57XX_REG_SOFT_MUTE, 0, 1, 1, 1),
	SOC_SINGLE("2.1 Mode", TAS57XX_REG_SYS_CTRL2, 2, 1, 0),
};

/* DAPM */
static const struct snd_soc_dapm_widget tas57xx_dapm_widgets[] = {
	SND_SOC_DAPM_DAC("DACL", NULL, SND_SOC_NOPM, 0, 0),
	SND_SOC_DAPM_DAC("DACR", NULL, SND_SOC_NOPM, 0, 0),
	SND_SOC_DAPM_OUTPUT("OUT_A"),
	SND_SOC_DAPM_OUTPUT("OUT_B"),
	SND_SOC_DAPM_OUTPUT("OUT_C"),
	SND_SOC_DAPM_OUTPUT("OUT_D"),
};

static const struct snd_soc_dapm_route tas57xx_dapm_routes[] = {
	{ "DACL",  NULL, "Playback" },
	{ "DACR",  NULL, "Playback" },
	{ "OUT_A", NULL, "DACL" },
	{ "OUT_B", NULL, "DACL" },
	{ "OUT_C", NULL, "DACR" },
	{ "OUT_D", NULL, "DACR" },
};

static int tas57xx_set_bias_level(struct snd_soc_component *component,
				  enum snd_soc_bias_level level)
{
	struct tas57xx_private *priv = snd_soc_component_get_drvdata(component);

	switch (level) {
	case SND_SOC_BIAS_ON:
		break;
	case SND_SOC_BIAS_PREPARE:
		break;
	case SND_SOC_BIAS_STANDBY:
		if (snd_soc_dapm_get_bias_level(snd_soc_component_to_dapm(component)) == SND_SOC_BIAS_OFF) {
			if (!IS_ERR_OR_NULL(priv->mclk))
				clk_prepare_enable(priv->mclk);
			tas57xx_start(component);
		}
		break;
	case SND_SOC_BIAS_OFF:
		tas57xx_stop(component);
		if (!IS_ERR_OR_NULL(priv->mclk))
			clk_disable_unprepare(priv->mclk);
		break;
	}
	return 0;
}

static const struct snd_soc_component_driver tas57xx_component_driver = {
	.set_bias_level		= tas57xx_set_bias_level,
	.controls		= tas57xx_controls,
	.num_controls		= ARRAY_SIZE(tas57xx_controls),
	.dapm_widgets		= tas57xx_dapm_widgets,
	.num_dapm_widgets	= ARRAY_SIZE(tas57xx_dapm_widgets),
	.dapm_routes		= tas57xx_dapm_routes,
	.num_dapm_routes	= ARRAY_SIZE(tas57xx_dapm_routes),
	.use_pmdown_time	= 1,
	.endianness		= 1,
};

static struct snd_soc_dai_driver tas57xx_dai = {
	.name = "tas57xx-hifi",
	.playback = {
		.stream_name	= "Playback",
		.channels_min	= 2,
		.channels_max	= 2,
		.rates		= TAS57XX_PCM_RATES,
		.formats	= TAS57XX_PCM_FORMATS,
	},
	.ops = &tas57xx_dai_ops,
};

/* Parse DT properties */
static int tas57xx_parse_dt(struct device *dev, struct tas57xx_private *priv)
{
	struct device_node *np = dev->of_node;

	/* Default routing values */
	priv->input_mux = 0x00017772;
	priv->output_mux = 0x01021345;
	priv->ch4_select = 0x00004303;

	of_property_read_u32(np, "ti,input-mux", &priv->input_mux);
	of_property_read_u32(np, "ti,output-mux", &priv->output_mux);
	of_property_read_u32(np, "ti,ch4-select", &priv->ch4_select);

	/* 2.1 mode setup */
	priv->mode = TAS57XX_CTRL2_MIDZ; /* mid-Z always enabled */
	if (of_property_match_string(np, "ti,mode", "2.1") == 0)
		priv->mode |= TAS57XX_CTRL2_MODE_21;

	/* Store initial volume values (applied after GPIO reset in probe) */
	priv->init_master_vol = 0x40;
	priv->init_ch1_vol = 0x46;
	priv->init_ch2_vol = 0x46;
	priv->init_ch3_vol = 0x30;
	{
		u32 val;
		if (!of_property_read_u32(np, "ti,initial-master-vol", &val))
			priv->init_master_vol = val;
		if (!of_property_read_u32(np, "ti,initial-ch1-vol", &val))
			priv->init_ch1_vol = val;
		if (!of_property_read_u32(np, "ti,initial-ch2-vol", &val))
			priv->init_ch2_vol = val;
		if (!of_property_read_u32(np, "ti,initial-ch3-vol", &val))
			priv->init_ch3_vol = val;
	}

	return 0;
}

static int tas57xx_i2c_probe(struct i2c_client *i2c)
{
	struct tas57xx_private *priv;
	struct device *dev = &i2c->dev;
	int ret, id;

	priv = devm_kzalloc(dev, sizeof(*priv), GFP_KERNEL);
	if (!priv)
		return -ENOMEM;

	priv->i2c = i2c;
	i2c_set_clientdata(i2c, priv);

	priv->regmap = devm_regmap_init_i2c(i2c, &tas57xx_regmap);
	if (IS_ERR(priv->regmap)) {
		ret = PTR_ERR(priv->regmap);
		dev_err(dev, "Failed to create regmap: %d\n", ret);
		return ret;
	}

	priv->mclk = devm_clk_get(dev, "mclk");
	if (IS_ERR(priv->mclk) && PTR_ERR(priv->mclk) != -ENOENT)
		return PTR_ERR(priv->mclk);

	/* Parse DT properties */
	tas57xx_parse_dt(dev, priv);

	/* Request and configure GPIOs via descriptor API (respects DT active-low flags) */
	priv->npdn = devm_gpiod_get_optional(dev, "ti,pdn", GPIOD_OUT_LOW);
	if (IS_ERR(priv->npdn)) {
		dev_warn(dev, "ti,pdn-gpio unavailable: %ld\n", PTR_ERR(priv->npdn));
		priv->npdn = NULL;
	}

	priv->boost_pwr = devm_gpiod_get_optional(dev, "ti,amp-pwr", GPIOD_OUT_LOW);
	if (IS_ERR(priv->boost_pwr)) {
		dev_warn(dev, "ti,amp-pwr-gpio unavailable: %ld\n", PTR_ERR(priv->boost_pwr));
		priv->boost_pwr = NULL;
	}

	priv->nreset = devm_gpiod_get_optional(dev, "ti,reset", GPIOD_OUT_HIGH);
	if (IS_ERR(priv->nreset)) {
		dev_warn(dev, "ti,reset-gpio unavailable: %ld\n", PTR_ERR(priv->nreset));
		priv->nreset = NULL;
	} else if (priv->nreset) {
		usleep_range(100, 200);
		gpiod_set_value_cansleep(priv->nreset, 0);
		msleep(15);
	}

	/* Verify device ID (TAS5731 always returns 0x00) */
	ret = regmap_read(priv->regmap, TAS57XX_REG_DEV_ID, &id);
	if (ret < 0) {
		dev_err(dev, "Failed to read device ID: %d\n", ret);
		return ret;
	}
	if (id != 0x00) {
		dev_err(dev, "Unexpected device ID: 0x%02x (expected 0x00)\n",
			id);
		return -ENODEV;
	}

	/* Clear error register and verify */
	regmap_write(priv->regmap, TAS57XX_REG_ERR_STATUS, 0x00);
	regmap_read(priv->regmap, TAS57XX_REG_ERR_STATUS, &id);
	if (id != 0x00)
		dev_warn(dev, "TAS57XX error after reset: 0x%02x\n", id);

	/* Seed initial volumes & defaults into regcache after reset */
	regmap_write(priv->regmap, TAS57XX_REG_MASTER_VOL, priv->init_master_vol);
	regmap_write(priv->regmap, TAS57XX_REG_CH1_VOL, priv->init_ch1_vol);
	regmap_write(priv->regmap, TAS57XX_REG_CH2_VOL, priv->init_ch2_vol);
	regmap_write(priv->regmap, TAS57XX_REG_CH3_VOL, priv->init_ch3_vol);
	regmap_write(priv->regmap, TAS57XX_REG_SOFT_MUTE, 0x00);
	regmap_write(priv->regmap, TAS57XX_REG_SYS_CTRL2, priv->mode | TAS57XX_CTRL2_SHUTDOWN);

	dev_info(dev, "TAS5731 detected on I2C 0x%02x\n", i2c->addr);

	return devm_snd_soc_register_component(dev, &tas57xx_component_driver,
					       &tas57xx_dai, 1);
}

static const struct of_device_id tas57xx_of_match[] = {
	{ .compatible = "ti,tas57xx" },
	{ }
};
MODULE_DEVICE_TABLE(of, tas57xx_of_match);

static const struct i2c_device_id tas57xx_i2c_id[] = {
	{ "tas57xx" },
	{ }
};
MODULE_DEVICE_TABLE(i2c, tas57xx_i2c_id);

static struct i2c_driver tas57xx_i2c_driver = {
	.driver = {
		.name		= "tas57xx",
		.of_match_table	= tas57xx_of_match,
	},
	.probe		= tas57xx_i2c_probe,
	.id_table	= tas57xx_i2c_id,
};
module_i2c_driver(tas57xx_i2c_driver);

MODULE_DESCRIPTION("ASoC TAS57XX (TAS5731) driver for Aether Cone");
MODULE_AUTHOR("Ported from Morse Project stock driver");
MODULE_LICENSE("GPL");
